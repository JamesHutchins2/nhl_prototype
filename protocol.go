// The JSON messages the server reads and writes. See ARCHITECTURE.md, "Events" and "Server → client messages".
//
// The server checks that an event is well formed (known type, the fields that type needs, a state object that is
// not too big). It does not check whether the event makes sense in the game: that is the caller page's job.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"unicode/utf8"
)

const (
	maxMessageBytes = 4096 // largest frame or POST body accepted from a caller
	maxStateBytes   = 1024 // largest `state` snapshot accepted, once compacted
)

// Values a `team` or `leftTeam` field may take.
var validTeams = map[string]bool{"home": true, "away": true}

// Values a `period` field may take, in game order.
var validPeriods = map[string]bool{"P1": true, "P2": true, "P3": true, "OT": true, "SHOOTOUT": true}

func isRegulation(period string) bool {
	return period == "P1" || period == "P2" || period == "P3"
}

// extraField names the one extra field an event type carries besides seq, type, tappedAt and state.
type extraField string

const (
	noExtraField  extraField = ""
	teamField     extraField = "team"
	periodField   extraField = "period"
	leftTeamField extraField = "leftTeam"
	undoesField   extraField = "undoes"
)

// eventTypes lists every event type and the extra field it must carry.
// delayed_penalty_off may also carry `minutes` (2, 4 or 5); see validateEvent.
var eventTypes = map[string]extraField{
	"sides_confirmed":       leftTeamField,
	"period_changed":        periodField,
	"danger":                noExtraField,
	"safe":                  noExtraField,
	"possession":            teamField,
	"delayed_penalty_on":    teamField,
	"delayed_penalty_off":   teamField,
	"goal":                  teamField,
	"review_on":             noExtraField,
	"review_off":            noExtraField,
	"puck_live":             noExtraField,
	"puck_dead":             noExtraField,
	"goalie_pulled":         teamField,
	"goalie_back":           teamField,
	"shootout_shooter":      teamField,
	"shootout_shot_started": noExtraField,
	"shootout_goal":         noExtraField,
	"shootout_miss":         noExtraField,
	"undo":                  undoesField,
}

// Event is one caller event. As read from the caller ReceivedAt is 0; in the log the server has set it.
// The field order here is the field order of every log line.
type Event struct {
	Seq        int64           `json:"seq"`
	Type       string          `json:"type"`
	Team       string          `json:"team,omitempty"`
	Period     string          `json:"period,omitempty"`
	Minutes    int             `json:"minutes,omitempty"`
	LeftTeam   string          `json:"leftTeam,omitempty"`
	Undoes     int64           `json:"undoes,omitempty"`
	TappedAt   int64           `json:"tappedAt"`
	ReceivedAt int64           `json:"receivedAt,omitempty"`
	State      json.RawMessage `json:"state"`
}

// incomingEvent is Event as the caller sends it. Pointers tell "missing" apart from a zero value.
type incomingEvent struct {
	Seq      *int64          `json:"seq"`
	Type     string          `json:"type"`
	Team     *string         `json:"team"`
	Period   *string         `json:"period"`
	Minutes  *int            `json:"minutes"`
	LeftTeam *string         `json:"leftTeam"`
	Undoes   *int64          `json:"undoes"`
	TappedAt *int64          `json:"tappedAt"`
	State    json.RawMessage `json:"state"`
}

// parseEvent reads and checks one caller event (a WebSocket frame or a POST body).
// The error says what is wrong with it; such an event is ignored and never acknowledged.
func parseEvent(body []byte) (Event, error) {
	if !utf8.Valid(body) {
		return Event{}, errors.New("not valid UTF-8")
	}
	var in incomingEvent
	if err := json.Unmarshal(body, &in); err != nil {
		return Event{}, fmt.Errorf("not a JSON event: %w", err)
	}
	if in.Seq == nil || *in.Seq <= 0 {
		return Event{}, errors.New("seq must be a number above 0")
	}
	if in.TappedAt == nil {
		return Event{}, errors.New("tappedAt is missing")
	}
	extra, known := eventTypes[in.Type]
	if !known {
		return Event{}, fmt.Errorf("unknown event type %q", in.Type)
	}

	event := Event{Seq: *in.Seq, Type: in.Type, TappedAt: *in.TappedAt}

	// Each optional field must be there exactly when the type needs it.
	if err := checkPresence(teamField, extra, in.Team != nil); err != nil {
		return Event{}, err
	}
	if err := checkPresence(periodField, extra, in.Period != nil); err != nil {
		return Event{}, err
	}
	if err := checkPresence(leftTeamField, extra, in.LeftTeam != nil); err != nil {
		return Event{}, err
	}
	if err := checkPresence(undoesField, extra, in.Undoes != nil); err != nil {
		return Event{}, err
	}
	switch extra {
	case teamField:
		if !validTeams[*in.Team] {
			return Event{}, fmt.Errorf("team must be home or away, not %q", *in.Team)
		}
		event.Team = *in.Team
	case periodField:
		if !validPeriods[*in.Period] {
			return Event{}, fmt.Errorf("unknown period %q", *in.Period)
		}
		event.Period = *in.Period
	case leftTeamField:
		if !validTeams[*in.LeftTeam] {
			return Event{}, fmt.Errorf("leftTeam must be home or away, not %q", *in.LeftTeam)
		}
		event.LeftTeam = *in.LeftTeam
	case undoesField:
		if *in.Undoes <= 0 {
			return Event{}, errors.New("undoes must be a seq above 0")
		}
		event.Undoes = *in.Undoes
	}

	// The penalty length is optional, and only on delayed_penalty_off.
	if in.Minutes != nil {
		if in.Type != "delayed_penalty_off" {
			return Event{}, fmt.Errorf("minutes is only for delayed_penalty_off, not %s", in.Type)
		}
		if m := *in.Minutes; m != 2 && m != 4 && m != 5 {
			return Event{}, fmt.Errorf("minutes must be 2, 4 or 5, not %d", m)
		}
		event.Minutes = *in.Minutes
	}

	var state bytes.Buffer
	if err := json.Compact(&state, in.State); err != nil || state.Len() == 0 || state.Bytes()[0] != '{' {
		return Event{}, errors.New("state must be a JSON object")
	}
	if state.Len() > maxStateBytes {
		return Event{}, fmt.Errorf("state is %d bytes, at most %d allowed", state.Len(), maxStateBytes)
	}
	event.State = state.Bytes()
	return event, nil
}

// checkPresence reports an error when field is present but the type does not take it, or missing when it does.
func checkPresence(field, needed extraField, present bool) error {
	switch {
	case field == needed && !present:
		return fmt.Errorf("%s is missing", field)
	case field != needed && present:
		return fmt.Errorf("%s does not belong on this event type", field)
	}
	return nil
}

// eventStateSummary is the part of an event's state the server reads (for the live safety feed).
type eventStateSummary struct {
	Period string  `json:"period"`
	Safety *string `json:"safety"`
}

// safetyAndPeriod reads state.safety ("", "danger" or "safe"; "" also for anything unexpected) and state.period.
func safetyAndPeriod(state json.RawMessage) (safety, period string) {
	var summary eventStateSummary
	json.Unmarshal(state, &summary)
	if summary.Safety != nil && (*summary.Safety == "danger" || *summary.Safety == "safe") {
		safety = *summary.Safety
	}
	return safety, summary.Period
}

// gameLine is the first line of every log file: which game it is.
type gameLine struct {
	Game      gameInfo `json:"game"`
	CreatedAt int64    `json:"createdAt"`
}

type gameInfo struct {
	ID   string `json:"id"`
	Home string `json:"home"`
	Away string `json:"away"`
}

// ---------------------------------------------------------------- server -> client messages

// historyMessage is sent to every caller and trader when it connects (and as the /caller/history response).
type historyMessage struct {
	Type            string            `json:"type"` // "history"
	ServerTime      int64             `json:"serverTime"`
	CallerConnected bool              `json:"callerConnected"`
	ResumedAfterSeq int64             `json:"resumedAfterSeq,omitempty"`
	Events          []json.RawMessage `json:"events"`
}

func ackMessage(seq int64) []byte {
	return mustJSON(struct {
		Type string `json:"type"`
		Seq  int64  `json:"seq"`
	}{"ack", seq})
}

func eventMessage(logLine []byte) []byte {
	return mustJSON(struct {
		Type  string          `json:"type"`
		Event json.RawMessage `json:"event"`
	}{"event", logLine})
}

func callerStatusMessage(connected bool) []byte {
	return mustJSON(struct {
		Type      string `json:"type"`
		Connected bool   `json:"connected"`
		At        int64  `json:"at"`
	}{"caller_status", connected, nowMillis()})
}

// mustJSON marshals values that cannot fail to marshal (fixed structs of plain fields).
func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
