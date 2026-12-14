package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// postJSON posts a prompt (or anything) as application/json.
func postJSON(t *testing.T, _ any, url, body, user, password string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(user, password)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

// inboundEnvelope reads the server messages that carry inbound messages.
type inboundEnvelope struct {
	Type    string           `json:"type"`
	ID      string           `json:"id"`
	At      int64            `json:"at"`
	Inbound *Inbound         `json:"inbound"`
	Seen    map[string]int64 `json:"seen"`
}

// read reads one raw message from a test socket.
func (s *testSocket) read(timeout time.Duration) []byte {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	_, b, err := s.ws.Read(ctx)
	if err != nil {
		s.t.Fatalf("no message: %v", err)
	}
	return b
}

// historyInbound reads a history message and returns its inbound messages and seen map.
func (s *testSocket) historyInbound() ([]Inbound, map[string]int64, serverMessage) {
	s.t.Helper()
	b := s.read(2 * time.Second)
	var history struct {
		serverMessage
		Inbound []Inbound        `json:"inbound"`
		Seen    map[string]int64 `json:"seen"`
	}
	if err := json.Unmarshal(b, &history); err != nil || history.Type != "history" {
		s.t.Fatalf("want a history, got %s", b)
	}
	return history.Inbound, history.Seen, history.serverMessage
}

func (s *testSocket) expectInbound() Inbound {
	s.t.Helper()
	b := s.read(2 * time.Second)
	var message inboundEnvelope
	if err := json.Unmarshal(b, &message); err != nil || message.Type != "inbound" || message.Inbound == nil {
		s.t.Fatalf("want an inbound message, got %s", b)
	}
	return *message.Inbound
}

const goalPrompt = `{"type":"prompt","sentAt":1765213459000,"prompt":{
	"about":{"kind":"goal","seq":2},"field":"goal_team","theirs":"away","mine":"home","text":"check the replay",
	"context":{"atSeq":2,"period":"P2","score":{"home":1,"away":1},
		"penalties":[{"team":"home","delayed":true,"ref":"p1"},{"team":"away","outcome":"minor"}],
		"subject":{"kind":"goal","team":"home","ordinal":2,"of":2},"note":"model view","extra":"dropped"}}}`

func TestPromptFlow(t *testing.T) {
	ts, dataDir, s := startServer(t)
	url := ts.URL + "/trader/prompt" + gameQuery
	caller := dial(t, ts, "/caller/ws"+gameQuery, "caller", "cpass")
	if inbound, _, _ := caller.historyInbound(); len(inbound) != 0 {
		t.Fatalf("new game has inbound messages: %+v", inbound)
	}
	trader := dial(t, ts, "/trader/ws"+gameQuery, "trader", "tpass")
	trader.expect("history")
	for seq := int64(1); seq <= 2; seq++ {
		caller.send(goal(seq))
		caller.expect("ack")
		trader.expect("event")
	}

	// Only a logged-in trader may send one, and only as JSON.
	if status, _ := postJSON(t, ts, url, goalPrompt, "caller", "cpass"); status != 401 {
		t.Fatalf("prompt as caller: %d", status)
	}
	if status, _ := post(t, ts, "/trader/prompt"+gameQuery, goalPrompt, "trader", "tpass"); status != 415 {
		t.Fatalf("prompt without the JSON content type: %d", status)
	}

	status, body := postJSON(t, ts, url, goalPrompt, "trader", "tpass")
	var recorded Inbound
	if err := json.Unmarshal([]byte(body), &recorded); status != 200 || err != nil {
		t.Fatalf("prompt: %d %s", status, body)
	}
	prompt := recorded.Prompt
	if recorded.ID != "t1" || recorded.Type != "prompt" || recorded.AfterSeq != 2 || recorded.From != "trader" ||
		recorded.SentAt != 1765213459000 || recorded.ReceivedAt == 0 || prompt == nil || prompt.ID != "t1" ||
		prompt.About != (promptAbout{Kind: "goal", Seq: 2}) || prompt.Field != "goal_team" ||
		string(prompt.Theirs) != `"away"` || string(prompt.Mine) != `"home"` || prompt.Text != "check the replay" {
		t.Fatalf("recorded prompt: %s", body)
	}
	// The context is logged as the server understood it: known parts only.
	context := prompt.Context
	if context == nil || context.AtSeq != 2 || context.Period != "P2" || *context.Score != (contextScore{Home: 1, Away: 1}) ||
		len(*context.Penalties) != 2 || (*context.Penalties)[0] != (contextPenalty{Team: "home", Delayed: true, Ref: "p1"}) ||
		(*context.Penalties)[1] != (contextPenalty{Team: "away", Outcome: "minor"}) ||
		*context.Subject != (contextSubject{Kind: "goal", Team: "home", Ordinal: 2, Of: 2}) || context.Note != "model view" ||
		strings.Contains(body, "dropped") {
		t.Fatalf("recorded context: %s", body)
	}

	// Both the caller and the trader get it live, with the context.
	for _, socket := range []*testSocket{caller, trader} {
		got := socket.expectInbound()
		if got.ID != "t1" || got.AfterSeq != 2 || got.Prompt == nil || got.Prompt.Context == nil || got.Prompt.Context.Period != "P2" {
			t.Fatalf("live inbound: %+v", got)
		}
	}

	// The log line: {"inbound": {...}}, after the two events, never in the caller's seq.
	lines := readLogLines(t, dataDir, "g1")
	if len(lines) != 4 || !strings.HasPrefix(lines[3], `{"inbound":{"id":"t1","type":"prompt","afterSeq":2,"from":"trader",`) ||
		!strings.Contains(lines[3], `"context":{"atSeq":2,"period":"P2","score":{"home":1,"away":1}`) {
		t.Fatalf("log: %q", lines)
	}

	// The phone says it has shown it: logged once, traders told once.
	caller.send(`{"type":"inbound_seen","ids":["t1","nope"]}`)
	var seen inboundEnvelope
	if json.Unmarshal(trader.read(2*time.Second), &seen); seen.Type != "inbound_seen" || seen.ID != "t1" || seen.At == 0 {
		t.Fatalf("inbound_seen: %+v", seen)
	}
	if status, _ := post(t, ts, "/caller/seen"+gameQuery, `{"type":"inbound_seen","ids":["t1"]}`, "caller", "cpass"); status != 204 {
		t.Fatalf("seen over HTTP: %d", status)
	}
	if status, _ := post(t, ts, "/caller/seen"+gameQuery, `{"type":"other"}`, "caller", "cpass"); status != 400 {
		t.Fatalf("bad seen report: %d", status)
	}

	// The caller answers with a normal sequenced event; traders see it as an event. The seq goes on from 2.
	caller.send(event(3, "prompt_answer", `"ref":"t1","answer":"accept_theirs"`))
	if ack := caller.expect("ack"); ack.Seq != 3 {
		t.Fatalf("answer ack: %+v", ack)
	}
	if answer := parseLogLine(t, trader.expect("event").Event); answer.Seq != 3 || answer.Type != "prompt_answer" {
		t.Fatalf("answer event: %+v", answer)
	}

	// A second prompt, then its withdrawal. The server does not check that the prompt exists (replay ignores it).
	if status, body := postJSON(t, ts, url, `{"type":"prompt","prompt":{"field":"note","text":"hello"}}`, "trader", "tpass"); status != 200 ||
		!strings.Contains(body, `"id":"t2"`) || !strings.Contains(body, `"afterSeq":3`) || !strings.Contains(body, `"about":{"kind":"none"}`) {
		t.Fatalf("second prompt: %d %s", status, body)
	}
	caller.expectInbound()
	trader.expectInbound()
	if status, body := postJSON(t, ts, url, `{"type":"prompt_withdrawn","promptRef":"t2"}`, "trader", "tpass"); status != 200 ||
		!strings.Contains(body, `"id":"t3","type":"prompt_withdrawn","afterSeq":3`) || !strings.Contains(body, `"promptRef":"t2"`) {
		t.Fatalf("withdraw: %d %s", status, body)
	}
	if withdrawn := caller.expectInbound(); withdrawn.Type != "prompt_withdrawn" || withdrawn.PromptRef != "t2" {
		t.Fatalf("withdrawn to caller: %+v", withdrawn)
	}
	trader.expectInbound()

	// A message with an id already in the log is dropped: the logged one comes back, nothing is sent again.
	if status, body := postJSON(t, ts, url, `{"id":"t2","type":"prompt","prompt":{"field":"note","text":"again"}}`, "trader", "tpass"); status != 200 ||
		!strings.Contains(body, `"text":"hello"`) {
		t.Fatalf("duplicate id: %d %s", status, body)
	}
	// A sender may name its own id (the selection service will).
	if status, body := postJSON(t, ts, url, `{"id":"pss-1","type":"prompt","prompt":{"field":"period","theirs":"P2"}}`, "trader", "tpass"); status != 200 ||
		!strings.Contains(body, `"id":"pss-1"`) {
		t.Fatalf("own id: %d %s", status, body)
	}
	caller.expectInbound()
	trader.expectInbound()

	// History for a new trader and for a resuming caller: every inbound message, and what was seen.
	late := dial(t, ts, "/trader/ws"+gameQuery, "trader", "tpass")
	inbound, seenMap, _ := late.historyInbound()
	if len(inbound) != 4 || inbound[0].ID != "t1" || inbound[2].Type != "prompt_withdrawn" || inbound[3].ID != "pss-1" || seenMap["t1"] == 0 || len(seenMap) != 1 {
		t.Fatalf("trader history: %+v %v", inbound, seenMap)
	}
	resumed := dial(t, ts, "/caller/ws"+gameQuery+"&afterSeq=3", "caller", "cpass")
	inbound, _, history := resumed.historyInbound()
	if history.ResumedAfterSeq != 3 || len(history.Events) != 0 || len(inbound) != 4 {
		t.Fatalf("resumed caller: %+v, %d inbound", history, len(inbound))
	}
	r := get(t, ts, "/caller/history"+gameQuery+"&afterSeq=3", "caller", "cpass", nil)
	var overHTTP struct {
		Inbound []Inbound `json:"inbound"`
	}
	if json.NewDecoder(r.Body).Decode(&overHTTP); len(overHTTP.Inbound) != 4 {
		t.Fatalf("HTTP history: %d inbound", len(overHTTP.Inbound))
	}

	// Restart: everything is read back from the log.
	for _, socket := range []*testSocket{caller, trader, late, resumed} {
		socket.ws.Close(websocket.StatusNormalClosure, "")
	}
	waitUnloaded(t, s)
	again := dial(t, ts, "/caller/ws"+gameQuery, "caller", "cpass")
	inbound, seenMap, history = again.historyInbound()
	if len(history.Events) != 3 || len(inbound) != 4 || inbound[0].Prompt == nil || inbound[0].Prompt.Context == nil ||
		inbound[0].Prompt.Context.Subject.Ordinal != 2 || inbound[2].PromptRef != "t2" || seenMap["t1"] == 0 {
		t.Fatalf("after restart: %d events, %+v %v", len(history.Events), inbound, seenMap)
	}
	// The next generated id does not clash with one already used.
	if status, body := postJSON(t, ts, url, `{"type":"prompt","prompt":{"field":"note","text":"x"}}`, "trader", "tpass"); status != 200 ||
		!strings.Contains(body, `"id":"t5"`) {
		t.Fatalf("id after restart: %d %s", status, body)
	}
	// And the caller's seq is untouched by all of it.
	again.expectInbound()
	again.send(goal(4))
	if ack := again.expect("ack"); ack.Seq != 4 {
		t.Fatalf("seq after prompts: %+v", ack)
	}
}

// A prompt sent while no caller is connected (or the game is not even loaded) waits in the log.
func TestPromptWhileCallerOffline(t *testing.T) {
	ts, _, s := startServer(t)
	status, body := postJSON(t, ts, ts.URL+"/trader/prompt"+gameQuery,
		`{"type":"prompt","prompt":{"about":{"kind":"none"},"field":"missing_goal","theirs":"home"}}`, "trader", "tpass")
	if status != 200 || !strings.Contains(body, `"afterSeq":0`) {
		t.Fatalf("prompt with no caller: %d %s", status, body)
	}
	waitUnloaded(t, s)
	caller := dial(t, ts, "/caller/ws"+gameQuery, "caller", "cpass")
	inbound, seen, _ := caller.historyInbound()
	if len(inbound) != 1 || inbound[0].ID != "t1" || inbound[0].Prompt.Field != "missing_goal" || len(seen) != 0 {
		t.Fatalf("history on connect: %+v", inbound)
	}
}

func TestPromptValidation(t *testing.T) {
	long := strings.Repeat("x", 600)
	manyPenalties := strings.TrimSuffix(strings.Repeat(`{"team":"home"},`, 25), ",")
	for name, body := range map[string]string{
		"not json":            `nope`,
		"unknown type":        `{"type":"confirmed"}`,
		"prompt without one":  `{"type":"prompt"}`,
		"no field":            `{"type":"prompt","prompt":{"text":"hi"}}`,
		"bad field":           `{"type":"prompt","prompt":{"field":"Goal Team","text":"hi"}}`,
		"nothing to say":      `{"type":"prompt","prompt":{"field":"note"}}`,
		"bad about kind":      `{"type":"prompt","prompt":{"about":{"kind":"fight"},"field":"note","text":"hi"}}`,
		"bad about ref":       `{"type":"prompt","prompt":{"about":{"kind":"penalty","ref":"a b"},"field":"note","text":"hi"}}`,
		"negative about seq":  `{"type":"prompt","prompt":{"about":{"kind":"goal","seq":-1},"field":"note","text":"hi"}}`,
		"big theirs":          `{"type":"prompt","prompt":{"field":"note","theirs":"` + long + `"}}`,
		"big mine":            `{"type":"prompt","prompt":{"field":"note","text":"hi","mine":"` + long + `"}}`,
		"long text":           `{"type":"prompt","prompt":{"field":"note","text":"` + long + `"}}`,
		"control characters":  `{"type":"prompt","prompt":{"field":"note","text":"a\u0007b"}}`,
		"bad id":              `{"id":"a b","type":"prompt","prompt":{"field":"note","text":"hi"}}`,
		"context period":      `{"type":"prompt","prompt":{"field":"note","text":"hi","context":{"period":"P9"}}}`,
		"context score":       `{"type":"prompt","prompt":{"field":"note","text":"hi","context":{"score":{"home":-1,"away":0}}}}`,
		"context score text":  `{"type":"prompt","prompt":{"field":"note","text":"hi","context":{"score":"1-1"}}}`,
		"context team":        `{"type":"prompt","prompt":{"field":"note","text":"hi","context":{"penalties":[{"team":"BUF"}]}}}`,
		"context outcome":     `{"type":"prompt","prompt":{"field":"note","text":"hi","context":{"penalties":[{"team":"home","outcome":"long"}]}}}`,
		"context too many":    `{"type":"prompt","prompt":{"field":"note","text":"hi","context":{"penalties":[` + manyPenalties + `]}}}`,
		"context subject":     `{"type":"prompt","prompt":{"field":"note","text":"hi","context":{"subject":{"kind":"penalty","ordinal":0}}}}`,
		"context long note":   `{"type":"prompt","prompt":{"field":"note","text":"hi","context":{"note":"` + long + `"}}}`,
		"withdraw nothing":    `{"type":"prompt_withdrawn"}`,
		"withdraw bad ref":    `{"type":"prompt_withdrawn","promptRef":"a b"}`,
		"withdraw and prompt": `{"type":"prompt_withdrawn","promptRef":"t1","prompt":{"field":"note","text":"hi"}}`,
	} {
		if _, err := parseInbound([]byte(body), "trader"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// Whatever the body says, `from` is the route's.
	message, err := parseInbound([]byte(`{"type":"prompt","from":"pss","prompt":{"field":"new_kind_of_claim","theirs":{"a":[1,2]},"context":{}}}`), "trader")
	if err != nil || message.From != "trader" || message.Prompt.About.Kind != "none" || string(message.Prompt.Theirs) != `{"a":[1,2]}` {
		t.Fatalf("unknown field name: %+v %v", message, err)
	}

	// Over HTTP: 400 with the reason, 413 when the body is too big, and nothing reaches the log.
	ts, dataDir, _ := startServer(t)
	url := ts.URL + "/trader/prompt" + gameQuery
	if status, body := postJSON(t, ts, url, `{"type":"prompt","prompt":{"field":"note"}}`, "trader", "tpass"); status != 400 || !strings.Contains(body, "needs") {
		t.Fatalf("bad prompt: %d %s", status, body)
	}
	if status, _ := postJSON(t, ts, url, `{"type":"prompt","prompt":{"field":"note","text":"`+strings.Repeat("x", 9000)+`"}}`, "trader", "tpass"); status != 413 {
		t.Fatalf("huge prompt: %d", status)
	}
	if status, _ := postJSON(t, ts, ts.URL+"/trader/prompt?game=g1", `{}`, "trader", "tpass"); status != 400 {
		t.Fatalf("prompt without teams: %d", status)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "g1.jsonl")); err == nil {
		t.Fatal("a refused prompt created the log")
	}
}

// A log written before inbound messages existed loads as it always did.
func TestOldLogStillLoads(t *testing.T) {
	ts, dataDir, _ := startServer(t)
	old := `{"game":{"id":"g1","home":"ATL","away":"BOS"},"createdAt":1}` + "\n" + goal(1) + "\n" + goal(2) + "\n"
	if err := os.WriteFile(filepath.Join(dataDir, "g1.jsonl"), []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	caller := dial(t, ts, "/caller/ws"+gameQuery, "caller", "cpass")
	inbound, seen, history := caller.historyInbound()
	if len(history.Events) != 2 || len(inbound) != 0 || len(seen) != 0 {
		t.Fatalf("old log: %d events, %d inbound", len(history.Events), len(inbound))
	}
}
