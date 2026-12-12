package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseEventAcceptsEveryType(t *testing.T) {
	extras := map[extraField]string{
		noExtraField:  "",
		teamField:     `"team":"away"`,
		periodField:   `"period":"OT"`,
		leftTeamField: `"leftTeam":"home"`,
		undoesField:   `"undoes":1`,
	}
	for eventType, extra := range eventTypes {
		parsed, err := parseEvent([]byte(event(2, eventType, extras[extra])))
		if err != nil {
			t.Errorf("%s: %v", eventType, err)
			continue
		}
		if parsed.Seq != 2 || parsed.Type != eventType || parsed.TappedAt != 1765213456002 || parsed.ReceivedAt != 0 {
			t.Errorf("%s: %+v", eventType, parsed)
		}
	}
	parsed, err := parseEvent([]byte(event(2, "delayed_penalty_off", `"team":"home","minutes":5`)))
	if err != nil || parsed.Minutes != 5 || parsed.Team != "home" {
		t.Fatalf("delayed penalty with minutes: %+v %v", parsed, err)
	}
	// Unknown fields are ignored; the state is compacted.
	parsed, err = parseEvent([]byte(`{"seq":1,"type":"danger","tappedAt":5,"note":"hi","state":{ "period" : "P1" }}`))
	if err != nil || string(parsed.State) != `{"period":"P1"}` {
		t.Fatalf("unknown field / compacting: %+v %v", parsed, err)
	}
}

func TestParseEventRejects(t *testing.T) {
	for name, body := range map[string]string{
		"not json":              `not json`,
		"not an object":         `[1,2]`,
		"no seq":                `{"type":"danger","tappedAt":1,"state":{}}`,
		"seq 0":                 event(0, "danger", ""),
		"negative seq":          event(-1, "danger", ""),
		"no tappedAt":           `{"seq":1,"type":"danger","state":{}}`,
		"text tappedAt":         `{"seq":1,"type":"danger","tappedAt":"x","state":{}}`,
		"unknown type":          event(1, "nonsense", ""),
		"no type":               `{"seq":1,"tappedAt":1,"state":{}}`,
		"old short code":        event(1, "GH", ""),
		"goal without team":     event(1, "goal", ""),
		"bad team":              event(1, "goal", `"team":"HOME"`),
		"team on danger":        event(1, "danger", `"team":"home"`),
		"undo without undoes":   event(1, "undo", ""),
		"undoes 0":              event(1, "undo", `"undoes":0`),
		"undoes on goal":        event(1, "goal", `"team":"home","undoes":1`),
		"period missing":        event(1, "period_changed", ""),
		"bad period":            event(1, "period_changed", `"period":"Q4"`),
		"leftTeam missing":      event(1, "sides_confirmed", ""),
		"bad leftTeam":          event(1, "sides_confirmed", `"leftTeam":"left"`),
		"minutes 3":             event(1, "delayed_penalty_off", `"team":"home","minutes":3`),
		"minutes on penalty on": event(1, "delayed_penalty_on", `"team":"home","minutes":2`),
		"no state":              `{"seq":1,"type":"danger","tappedAt":1}`,
		"state an array":        `{"seq":1,"type":"danger","tappedAt":1,"state":[]}`,
		"state a string":        `{"seq":1,"type":"danger","tappedAt":1,"state":"P1,D"}`,
		"state too big":         `{"seq":1,"type":"danger","tappedAt":1,"state":{"x":"` + strings.Repeat("x", maxStateBytes) + `"}}`,
		"not UTF-8":             `{"seq":1,"type":"danger","tappedAt":1,"state":{"x":"` + "\xff" + `"}}`,
	} {
		if parsed, err := parseEvent([]byte(body)); err == nil {
			t.Errorf("%s: accepted %+v", name, parsed)
		}
	}
}

func TestSafetyAndPeriod(t *testing.T) {
	for state, want := range map[string]struct{ safety, period string }{
		testState("danger", "P2"):          {"danger", "P2"},
		testState("safe", "OT"):            {"safe", "OT"},
		testState("", "P1"):                {"", "P1"},
		`{"safety":"maybe","period":"P3"}`: {"", "P3"}, // an unexpected value counts as no state
		`{}`:                               {"", ""},
	} {
		if safety, period := safetyAndPeriod([]byte(state)); safety != want.safety || period != want.period {
			t.Errorf("safetyAndPeriod(%s) = %q, %q; want %q, %q", state, safety, period, want.safety, want.period)
		}
	}
}

func TestServerMessages(t *testing.T) {
	if got := string(ackMessage(42)); got != `{"type":"ack","seq":42}` {
		t.Errorf("ack: %s", got)
	}
	if got := string(eventMessage([]byte(`{"seq":1}`))); got != `{"type":"event","event":{"seq":1}}` {
		t.Errorf("event: %s", got)
	}
	if got := string(callerStatusMessage(true)); !strings.HasPrefix(got, `{"type":"caller_status","connected":true,"at":`) {
		t.Errorf("caller status: %s", got)
	}
}

// A log left in the old short-code format must not be opened (appending would mix formats and restart seq at 1).
func TestLoadGameRefusesOldFormat(t *testing.T) {
	dir := t.TempDir()
	old := `{"meta":{"g":"77","h":"TOR","a":"BOS"},"r":1}` + "\n" +
		`{"s":1,"e":"LA","t":1,"r":2,"z":",,1,0,0,,0,0,,,0,0,"}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "77.jsonl"), []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadGame(dir, "77", "TOR", "BOS"); !errors.Is(err, errOldLogFormat) {
		t.Fatalf("loadGame on an old-format log: got %v, want errOldLogFormat", err)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "77.jsonl"))
	if string(after) != old {
		t.Fatalf("old log was changed:\n%s", after)
	}
}
