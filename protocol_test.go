package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseEventAcceptsEveryType(t *testing.T) {
	examples := map[extraField]string{
		teamField:       `"team":"away"`,
		periodField:     `"period":"OT"`,
		leftTeamField:   `"leftTeam":"home"`,
		undoesField:     `"undoes":1`,
		refField:        `"ref":"p1"`,
		outcomeField:    `"outcome":"double_minor"`,
		answerField:     `"answer":"accept_theirs"`,
		targetKindField: `"targetKind":"goal"`,
		resultField:     `"result":"stands"`,
		scoredField:     `"scored":false`,
	}
	for eventType, needed := range eventTypes {
		var extras []string
		for _, field := range needed {
			extras = append(extras, examples[field])
		}
		parsed, err := parseEvent([]byte(event(2, eventType, strings.Join(extras, ","))))
		if err != nil {
			t.Errorf("%s: %v", eventType, err)
			continue
		}
		if parsed.Seq != 2 || parsed.Type != eventType || parsed.TappedAt != 1765213456002 || parsed.ReceivedAt != 0 {
			t.Errorf("%s: %+v", eventType, parsed)
		}
	}
	parsed, err := parseEvent([]byte(event(2, "penalty_outcome", `"ref":"p1","outcome":"no_penalty"`)))
	if err != nil || parsed.Ref != "p1" || parsed.Outcome != "no_penalty" {
		t.Fatalf("penalty outcome: %+v %v", parsed, err)
	}
	parsed, err = parseEvent([]byte(event(3, "penalty_called", `"team":"home","ref":"p3"`)))
	if err != nil || parsed.Ref != "p3" || parsed.Team != "home" {
		t.Fatalf("penalty called: %+v %v", parsed, err)
	}
	// Unknown fields are ignored; the state is compacted.
	parsed, err = parseEvent([]byte(`{"seq":1,"type":"danger","tappedAt":5,"note":"hi","state":{ "period" : "P1" }}`))
	if err != nil || string(parsed.State) != `{"period":"P1"}` {
		t.Fatalf("unknown field / compacting: %+v %v", parsed, err)
	}
}

func TestParseEventRejects(t *testing.T) {
	for name, body := range map[string]string{
		"not json":                `not json`,
		"not an object":           `[1,2]`,
		"no seq":                  `{"type":"danger","tappedAt":1,"state":{}}`,
		"seq 0":                   event(0, "danger", ""),
		"negative seq":            event(-1, "danger", ""),
		"no tappedAt":             `{"seq":1,"type":"danger","state":{}}`,
		"text tappedAt":           `{"seq":1,"type":"danger","tappedAt":"x","state":{}}`,
		"unknown type":            event(1, "nonsense", ""),
		"no type":                 `{"seq":1,"tappedAt":1,"state":{}}`,
		"old short code":          event(1, "GH", ""),
		"answer not known":        event(1, "prompt_answer", `"ref":"t1","answer":"maybe"`),
		"answer without ref":      event(1, "prompt_answer", `"answer":"keep_mine"`),
		"answer on a goal":        event(1, "goal", `"team":"home","answer":"keep_mine"`),
		"goal without team":       event(1, "goal", ""),
		"bad team":                event(1, "goal", `"team":"HOME"`),
		"team on danger":          event(1, "danger", `"team":"home"`),
		"undo without undoes":     event(1, "undo", ""),
		"undoes 0":                event(1, "undo", `"undoes":0`),
		"undoes on goal":          event(1, "goal", `"team":"home","undoes":1`),
		"period missing":          event(1, "period_changed", ""),
		"bad period":              event(1, "period_changed", `"period":"Q4"`),
		"leftTeam missing":        event(1, "sides_confirmed", ""),
		"bad leftTeam":            event(1, "sides_confirmed", `"leftTeam":"left"`),
		"old delayed penalty on":  event(1, "delayed_penalty_on", `"team":"home"`),
		"old delayed penalty off": event(1, "delayed_penalty_off", `"team":"home","minutes":2`),
		"penalty without ref":     event(1, "penalty_called", `"team":"home"`),
		"penalty without team":    event(1, "penalty_called", `"ref":"p1"`),
		"arm down without ref":    event(1, "delayed_penalty_ended", ""),
		"arm down with team":      event(1, "delayed_penalty_ended", `"ref":"p1","team":"home"`),
		"outcome missing":         event(1, "penalty_outcome", `"ref":"p1"`),
		"outcome as minutes":      event(1, "penalty_outcome", `"ref":"p1","outcome":"2"`),
		"unknown outcome":         event(1, "penalty_outcome", `"ref":"p1","outcome":"short"`),
		"outcome on penalty call": event(1, "penalty_called", `"team":"home","ref":"p1","outcome":"minor"`),
		"bad ref":                 event(1, "delayed_penalty_ended", `"ref":"p 1"`),
		"empty ref":               event(1, "delayed_penalty_ended", `"ref":""`),
		"no state":                `{"seq":1,"type":"danger","tappedAt":1}`,
		"state an array":          `{"seq":1,"type":"danger","tappedAt":1,"state":[]}`,
		"state a string":          `{"seq":1,"type":"danger","tappedAt":1,"state":"P1,D"}`,
		"state too big":           `{"seq":1,"type":"danger","tappedAt":1,"state":{"x":"` + strings.Repeat("x", maxStateBytes) + `"}}`,
		"not UTF-8":               `{"seq":1,"type":"danger","tappedAt":1,"state":{"x":"` + "\xff" + `"}}`,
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

// The menu events: coach's challenge (a review with a team) and penalty shot.
func TestParseEventMenuEvents(t *testing.T) {
	parsed, err := parseEvent([]byte(event(4, "review_opened", `"ref":"r4","team":"home","targetKind":"goal","targetRef":"g3"`)))
	if err != nil || parsed.Ref != "r4" || parsed.Team != "home" || parsed.TargetKind != "goal" || parsed.TargetRef != "g3" {
		t.Fatalf("challenge: %+v %v", parsed, err)
	}
	if _, err = parseEvent([]byte(event(4, "review_opened", `"ref":"r4","targetKind":"none"`))); err != nil {
		t.Fatalf("review of nothing, no team: %v", err)
	}
	parsed, err = parseEvent([]byte(event(5, "review_result", `"ref":"r4","result":"stands","safetySet":true`)))
	if err != nil || parsed.Result != "stands" || !parsed.SafetySet {
		t.Fatalf("review result: %+v %v", parsed, err)
	}
	if _, err = parseEvent([]byte(event(5, "review_result", `"ref":"r4","result":"goal_awarded","team":"away"`))); err != nil {
		t.Fatalf("goal awarded: %v", err)
	}
	if _, err = parseEvent([]byte(event(5, "review_result", `"ref":"r4","result":"reduced","outcome":"minor"`))); err != nil {
		t.Fatalf("reduced: %v", err)
	}
	parsed, err = parseEvent([]byte(event(6, "penalty_shot_result", `"ref":"s5","scored":true`)))
	if err != nil || parsed.Scored == nil || !*parsed.Scored {
		t.Fatalf("penalty shot result: %+v %v", parsed, err)
	}
	if line := string(mustJSON(parsed)); !strings.Contains(line, `"scored":true`) {
		t.Fatalf("scored is not in the log line: %s", line)
	}
	parsed, _ = parseEvent([]byte(event(6, "penalty_shot_result", `"ref":"s5","scored":false`)))
	if line := string(mustJSON(parsed)); !strings.Contains(line, `"scored":false`) {
		t.Fatalf("scored false is not in the log line: %s", line)
	}
	for name, body := range map[string]string{
		"review without ref":         event(1, "review_opened", `"targetKind":"goal"`),
		"review without targetKind":  event(1, "review_opened", `"ref":"r1"`),
		"bad targetKind":             event(1, "review_opened", `"ref":"r1","targetKind":"icing"`),
		"bad targetRef":              event(1, "review_opened", `"ref":"r1","targetKind":"goal","targetRef":"a b"`),
		"result without result":      event(1, "review_result", `"ref":"r1"`),
		"bad result":                 event(1, "review_result", `"ref":"r1","result":"maybe"`),
		"result on a goal":           event(1, "goal", `"team":"home","result":"stands"`),
		"targetRef on review_result": event(1, "review_result", `"ref":"r1","result":"stands","targetRef":"g1"`),
		"shot without team":          event(1, "penalty_shot_awarded", `"ref":"s1"`),
		"shot result without scored": event(1, "penalty_shot_result", `"ref":"s1"`),
		"scored not a boolean":       event(1, "penalty_shot_result", `"ref":"s1","scored":"yes"`),
		"scored on shot start":       event(1, "penalty_shot_started", `"ref":"s1","scored":true`),
	} {
		if _, err := parseEvent([]byte(body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
