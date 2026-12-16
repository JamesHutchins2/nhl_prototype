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
	"regexp"
	"slices"
	"unicode/utf8"
)

const (
	maxMessageBytes = 32768 // largest frame or POST body accepted from a caller
	maxStateBytes   = 24576 // largest `state` snapshot accepted, once compacted (it lists every goal, penalty, review and penalty shot of the game)
)

// Values a `team` or `leftTeam` field may take.
var validTeams = map[string]bool{"home": true, "away": true}

// Values a `period` field may take, in game order.
var validPeriods = map[string]bool{"P1": true, "P2": true, "P3": true, "OT": true, "SHOOTOUT": true}

func isRegulation(period string) bool {
	return period == "P1" || period == "P2" || period == "P3"
}

// Values an `outcome` field may take: what a penalty turned out to be (the caller offers the first three and
// no_penalty; the others are accepted for later).
var validOutcomes = map[string]bool{
	"minor": true, "double_minor": true, "major": true, "match": true, "misconduct": true, "game_misconduct": true,
	"no_penalty": true, "rescinded": true,
}

// A `ref` names a record, e.g. a penalty "p12".
var validRef = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,40}$`)

// extraField names a field an event type carries besides seq, type, tappedAt and state.
type extraField string

const (
	teamField     extraField = "team"
	periodField   extraField = "period"
	leftTeamField extraField = "leftTeam"
	undoesField   extraField = "undoes"
	refField      extraField = "ref"
	outcomeField  extraField = "outcome"
	answerField   extraField = "answer"
	// The menu events (coach's challenge, penalty shot).
	targetKindField extraField = "targetKind"
	targetRefField  extraField = "targetRef"
	resultField     extraField = "result"
	scoredField     extraField = "scored"
)

// allExtraFields is every extra field, in the order they are checked.
var allExtraFields = []extraField{teamField, periodField, leftTeamField, undoesField, refField, outcomeField, answerField,
	targetKindField, targetRefField, resultField, scoredField}

// eventTypes lists every event type and the extra fields it must carry (no others are allowed).
var eventTypes = map[string][]extraField{
	"sides_confirmed":       {leftTeamField},
	"period_changed":        {periodField},
	"danger":                nil,
	"safe":                  nil,
	"possession":            {teamField},
	"penalty_called":        {teamField, refField},    // a delayed penalty's arm goes up: a new penalty record
	"delayed_penalty_ended": {refField},               // that penalty's arm comes down
	"penalty_outcome":       {refField, outcomeField}, // that penalty's length, at any time
	"goal":                  {teamField},
	"review_on":             nil,
	"review_off":            nil,
	"puck_live":             nil,
	"puck_dead":             nil,
	"goalie_pulled":         {teamField},
	"goalie_back":           {teamField},
	"shootout_shooter":      {teamField},
	"shootout_shot_started": nil,
	"shootout_goal":         nil,
	"shootout_miss":         nil,
	"undo":                  {undoesField},
	"prompt_answer":         {refField, answerField}, // the caller's answer to the prompt with that id (inbound.go)
	// The menu. A review with a team is a coach's challenge; ref is the new review's / shot's id.
	"review_opened":        {refField, targetKindField},
	"review_result":        {refField, resultField},
	"penalty_shot_awarded": {teamField, refField},
	"penalty_shot_started": {refField},
	"penalty_shot_result":  {refField, scoredField},
}

// optionalFields lists the extra fields an event type may carry besides the ones it must.
var optionalFields = map[string][]extraField{
	"review_opened": {teamField, targetRefField}, // team: the challenging team; targetRef: the goal / penalty it is about
	"review_result": {teamField, outcomeField},   // team: with goal_awarded; outcome: with reduced / upgraded
}

// Values a `targetKind` field may take: what a review is about.
var validTargetKinds = map[string]bool{"goal": true, "penalty": true, "penalty_shot": true, "none": true}

// Values a `result` field may take: how a review ended.
var validResults = map[string]bool{"stands": true, "overturned": true, "reduced": true, "upgraded": true, "goal_awarded": true}

// Values an `answer` field may take.
var validAnswers = map[string]bool{"keep_mine": true, "accept_theirs": true}

// Event is one caller event. As read from the caller ReceivedAt is 0; in the log the server has set it.
// The field order here is the field order of every log line.
type Event struct {
	Seq        int64           `json:"seq"`
	Type       string          `json:"type"`
	Team       string          `json:"team,omitempty"`
	Period     string          `json:"period,omitempty"`
	LeftTeam   string          `json:"leftTeam,omitempty"`
	Undoes     int64           `json:"undoes,omitempty"`
	Ref        string          `json:"ref,omitempty"`
	Outcome    string          `json:"outcome,omitempty"`
	Answer     string          `json:"answer,omitempty"`
	TargetKind string          `json:"targetKind,omitempty"`
	TargetRef  string          `json:"targetRef,omitempty"`
	Result     string          `json:"result,omitempty"`
	Scored     *bool           `json:"scored,omitempty"`
	SafetySet  bool            `json:"safetySet,omitempty"` // any type: this event set level 1, as rules.js worked out
	TappedAt   int64           `json:"tappedAt"`
	ReceivedAt int64           `json:"receivedAt,omitempty"`
	State      json.RawMessage `json:"state"`
}

// incomingEvent is Event as the caller sends it. Pointers tell "missing" apart from a zero value.
type incomingEvent struct {
	Seq        *int64          `json:"seq"`
	Type       string          `json:"type"`
	Team       *string         `json:"team"`
	Period     *string         `json:"period"`
	LeftTeam   *string         `json:"leftTeam"`
	Undoes     *int64          `json:"undoes"`
	Ref        *string         `json:"ref"`
	Outcome    *string         `json:"outcome"`
	Answer     *string         `json:"answer"`
	TargetKind *string         `json:"targetKind"`
	TargetRef  *string         `json:"targetRef"`
	Result     *string         `json:"result"`
	Scored     *bool           `json:"scored"`
	SafetySet  *bool           `json:"safetySet"`
	TappedAt   *int64          `json:"tappedAt"`
	State      json.RawMessage `json:"state"`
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
	needed, known := eventTypes[in.Type]
	if !known {
		return Event{}, fmt.Errorf("unknown event type %q", in.Type)
	}

	event := Event{Seq: *in.Seq, Type: in.Type, TappedAt: *in.TappedAt}

	// Each extra field must be there exactly when the type needs it.
	present := map[extraField]bool{
		teamField: in.Team != nil, periodField: in.Period != nil, leftTeamField: in.LeftTeam != nil,
		undoesField: in.Undoes != nil, refField: in.Ref != nil, outcomeField: in.Outcome != nil,
		answerField:     in.Answer != nil,
		targetKindField: in.TargetKind != nil, targetRefField: in.TargetRef != nil, resultField: in.Result != nil,
		scoredField: in.Scored != nil,
	}
	for _, field := range allExtraFields {
		switch wanted := slices.Contains(needed, field); {
		case wanted && !present[field]:
			return Event{}, fmt.Errorf("%s is missing", field)
		case !wanted && present[field] && !slices.Contains(optionalFields[in.Type], field):
			return Event{}, fmt.Errorf("%s does not belong on this event type", field)
		}
	}
	if in.Team != nil {
		if !validTeams[*in.Team] {
			return Event{}, fmt.Errorf("team must be home or away, not %q", *in.Team)
		}
		event.Team = *in.Team
	}
	if in.Period != nil {
		if !validPeriods[*in.Period] {
			return Event{}, fmt.Errorf("unknown period %q", *in.Period)
		}
		event.Period = *in.Period
	}
	if in.LeftTeam != nil {
		if !validTeams[*in.LeftTeam] {
			return Event{}, fmt.Errorf("leftTeam must be home or away, not %q", *in.LeftTeam)
		}
		event.LeftTeam = *in.LeftTeam
	}
	if in.Undoes != nil {
		if *in.Undoes <= 0 {
			return Event{}, errors.New("undoes must be a seq above 0")
		}
		event.Undoes = *in.Undoes
	}
	if in.Ref != nil {
		if !validRef.MatchString(*in.Ref) {
			return Event{}, fmt.Errorf("ref %q is not a valid id", *in.Ref)
		}
		event.Ref = *in.Ref
	}
	if in.Outcome != nil {
		if !validOutcomes[*in.Outcome] {
			return Event{}, fmt.Errorf("unknown penalty outcome %q", *in.Outcome)
		}
		event.Outcome = *in.Outcome
	}
	if in.Answer != nil {
		if !validAnswers[*in.Answer] {
			return Event{}, fmt.Errorf("answer must be keep_mine or accept_theirs, not %q", *in.Answer)
		}
		event.Answer = *in.Answer
	}
	if in.TargetKind != nil {
		if !validTargetKinds[*in.TargetKind] {
			return Event{}, fmt.Errorf("unknown targetKind %q", *in.TargetKind)
		}
		event.TargetKind = *in.TargetKind
	}
	if in.TargetRef != nil {
		if !validRef.MatchString(*in.TargetRef) {
			return Event{}, fmt.Errorf("targetRef %q is not a valid id", *in.TargetRef)
		}
		event.TargetRef = *in.TargetRef
	}
	if in.Result != nil {
		if !validResults[*in.Result] {
			return Event{}, fmt.Errorf("unknown review result %q", *in.Result)
		}
		event.Result = *in.Result
	}
	event.Scored = in.Scored
	event.SafetySet = in.SafetySet != nil && *in.SafetySet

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
	Game            gameInfo          `json:"game"` // the game line's id and teams
	ServerTime      int64             `json:"serverTime"`
	CallerConnected bool              `json:"callerConnected"`
	ResumedAfterSeq int64             `json:"resumedAfterSeq,omitempty"`
	Events          []json.RawMessage `json:"events"`
	Inbound         []json.RawMessage `json:"inbound"`        // every inbound message, in log order (inbound.go)
	Seen            map[string]int64  `json:"seen,omitempty"` // prompt id -> when the caller's phone showed it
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
