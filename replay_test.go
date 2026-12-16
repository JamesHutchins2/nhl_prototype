package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/coder/websocket"
)

const catalogueMessage = `{"type":"catalogue","games":[
	{"id":"304524","home":"PIT","away":"CGY","puckDrop":1795651684000,"lastRun":0},
	{"id":"304529","home":"BOS","away":"WNP","puckDrop":1795651695000,"lastRun":4},
	{"id":"bad id","home":"BOS","away":"WNP"}]}`

func startReplayServer(t *testing.T) (*httptest.Server, string, *server) {
	t.Helper()
	dataDir := t.TempDir()
	s := newServer(dataDir, newAccount("caller", "caller", "cpass"), newAccount("trader", "trader", "tpass"))
	s.replays = newReplayHub(newAccount("replay", "replay", "rpass"))
	ts := httptest.NewServer(s.routes())
	t.Cleanup(ts.Close)
	return ts, dataDir, s
}

type replayList struct {
	Linked  bool         `json:"linked"`
	Games   []replayGame `json:"games"`
	Playing *gameInfo    `json:"playing"`
}

func getReplays(t *testing.T, ts *httptest.Server) replayList {
	t.Helper()
	var list replayList
	if err := json.NewDecoder(get(t, ts, "/caller/replays", "caller", "cpass", nil).Body).Decode(&list); err != nil {
		t.Fatal(err)
	}
	return list
}

// waitForReplays polls the list until it looks as wanted: the runner's messages are handled in the background.
func waitForReplays(t *testing.T, ts *httptest.Server, wanted func(replayList) bool) replayList {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if list := getReplays(t, ts); wanted(list) {
			return list
		} else if time.Now().After(deadline) {
			t.Fatalf("the replay list never changed: %+v", list)
		}
	}
}

func connectRunner(t *testing.T, ts *httptest.Server) *testSocket {
	t.Helper()
	runner := dial(t, ts, "/replay/ws", "replay", "rpass")
	runner.send(catalogueMessage)
	waitForReplays(t, ts, func(l replayList) bool { return l.Linked })
	return runner
}

func (s *testSocket) command() replayCommand {
	s.t.Helper()
	var command replayCommand
	s.readInto(&command)
	return command
}

func (s *testSocket) readInto(into any) {
	s.t.Helper()
	if err := json.Unmarshal(s.read(2*time.Second), into); err != nil {
		s.t.Fatal(err)
	}
}

type replayMessage struct {
	Type         string `json:"type"`
	Linked       bool   `json:"linked"`
	State        string `json:"state"`
	PuckDropInMs *int64 `json:"puckDropInMs"`
}

func (s *testSocket) expectReplay(linked bool, state string) replayMessage {
	s.t.Helper()
	var message replayMessage
	s.readInto(&message)
	if message.Type != "replay" || message.Linked != linked || message.State != state {
		s.t.Fatalf("want a replay message, linked %t, state %q; got %+v", linked, state, message)
	}
	return message
}

func createRun(t *testing.T, ts *httptest.Server, body string) gameInfo {
	t.Helper()
	status, response := post(t, ts, "/caller/replays", body, "caller", "cpass")
	if status != 200 {
		t.Fatalf("create: %d %s", status, response)
	}
	var run gameInfo
	json.Unmarshal([]byte(response), &run)
	return run
}

const runQuery = "?game=304524-r1&home=PIT&away=CGY"

func TestReplaysAreOffWithoutAPassword(t *testing.T) {
	ts, _, _ := startServer(t)
	for _, path := range []string{"/caller/replays", "/replay/ws"} {
		if res := get(t, ts, path, "caller", "cpass", nil); res.StatusCode != 404 {
			t.Errorf("GET %s: %d, want 404", path, res.StatusCode)
		}
	}
	// a game whose id looks like a run is an ordinary game
	caller := dial(t, ts, "/caller/ws"+runQuery, "caller", "cpass")
	caller.expect("history")
	caller.send(goal(1))
	caller.expect("ack")
}

func TestReplayLogins(t *testing.T) {
	ts, _, _ := startReplayServer(t)
	for path, role := range map[string][2]string{
		"/replay/ws": {"caller", "cpass"}, "/caller/replays": {"replay", "rpass"}, "/trader/replays": {"caller", "cpass"},
	} {
		if res := get(t, ts, path, role[0], role[1], nil); res.StatusCode != 401 {
			t.Errorf("GET %s as %s: %d, want 401", path, role[0], res.StatusCode)
		}
	}
}

func TestReplayListAndRunIDs(t *testing.T) {
	ts, dataDir, _ := startReplayServer(t)
	if list := getReplays(t, ts); list.Linked || len(list.Games) != 0 {
		t.Fatalf("before the runner connects: %+v", list)
	}
	if status, _ := post(t, ts, "/caller/replays", `{"game":"304524"}`, "caller", "cpass"); status != 503 {
		t.Errorf("create with no runner: %d, want 503", status)
	}
	connectRunner(t, ts)
	if list := getReplays(t, ts); len(list.Games) != 2 || list.Playing != nil {
		t.Fatalf("list: %+v", list) // the one with a bad id is left out
	}
	for body, want := range map[string]int{`{"game":"999"}`: 404, `nonsense`: 400} {
		if status, _ := post(t, ts, "/caller/replays", body, "caller", "cpass"); status != want {
			t.Errorf("create %s: %d, want %d", body, status, want)
		}
	}

	if run := createRun(t, ts, `{"game":"304524"}`); run != (gameInfo{ID: "304524-r1", Home: "PIT", Away: "CGY"}) {
		t.Errorf("first run: %+v", run)
	}
	if run := createRun(t, ts, `{"game":"304524"}`); run.ID != "304524-r2" {
		t.Errorf("second run: %+v, want a number never used here", run)
	}
	if run := createRun(t, ts, `{"game":"304529"}`); run.ID != "304529-r5" {
		t.Errorf("run of a game the runner has played 4 times: %+v", run)
	}
	if line := parseLogLine(t, []byte(readLogLines(t, dataDir, "304524-r1")[0])); line.Game == nil || line.Game.Home != "PIT" {
		t.Errorf("the run's log: %+v", line)
	}
}

func TestReplayStartsWhenTheCallerConnects(t *testing.T) {
	ts, _, _ := startReplayServer(t)
	runner := connectRunner(t, ts)
	createRun(t, ts, `{"game":"304524"}`)
	dial(t, ts, "/trader/ws"+runQuery, "trader", "tpass").expect("history") // a trader starts nothing

	caller := dial(t, ts, "/caller/ws"+runQuery, "caller", "cpass")
	caller.expect("history")
	caller.expectReplay(true, "")
	if command := runner.command(); command != (replayCommand{Type: "start", Run: "304524-r1"}) {
		t.Fatalf("command: %+v", command)
	}
	runner.send(`{"type":"status","run":"304524-r1","state":"playing","puckDropInMs":15000}`)
	if in := caller.expectReplay(true, "playing").PuckDropInMs; in == nil || *in > 15000 || *in < 14000 {
		t.Errorf("puck drop in %v ms, want just under 15000", in)
	}
	if list := getReplays(t, ts); list.Playing == nil || list.Playing.ID != "304524-r1" || list.Playing.Home != "PIT" {
		t.Errorf("playing: %+v", list.Playing)
	}

	// Taps are taken as in any game, and a reload is told how the run stands at once.
	caller.send(goal(1))
	caller.expect("ack")
	caller.ws.CloseNow()
	again := dial(t, ts, "/caller/ws"+runQuery, "caller", "cpass")
	if history := again.expect("history"); len(history.Events) != 1 {
		t.Errorf("history after a reload: %+v", history)
	}
	again.expectReplay(true, "playing")
}

func TestReplayControls(t *testing.T) {
	ts, _, _ := startReplayServer(t)
	runner := connectRunner(t, ts)
	createRun(t, ts, `{"game":"304524"}`)
	nudge := `{"run":"304524-r1","action":"nudge","ms":-1000}`
	if status, _ := post(t, ts, "/caller/replay-control", nudge, "caller", "cpass"); status != 409 {
		t.Errorf("nudge before it plays: %d, want 409", status)
	}
	runner.send(`{"type":"status","run":"304524-r1","state":"playing","puckDropInMs":1}`)
	waitForReplays(t, ts, func(l replayList) bool { return l.Playing != nil })
	for body, want := range map[string]int{
		`{"run":"304524-r1","action":"nudge"}`:             400,
		`{"run":"304524-r1","action":"nudge","ms":999999}`: 400,
		`{"run":"304524-r1","action":"pause"}`:             400,
		`{"run":"304524-r2","action":"stop"}`:              409,
	} {
		if status, _ := post(t, ts, "/caller/replay-control", body, "caller", "cpass"); status != want {
			t.Errorf("%s: %d, want %d", body, status, want)
		}
	}
	if status, _ := post(t, ts, "/caller/replay-control", nudge, "caller", "cpass"); status != 204 {
		t.Errorf("nudge: %d", status)
	}
	if command := runner.command(); command != (replayCommand{Type: "nudge", Run: "304524-r1", Ms: -1000}) {
		t.Errorf("command: %+v", command)
	}

	// Another game: refused while this one plays, unless it is to be stopped.
	if status, _ := post(t, ts, "/caller/replays", `{"game":"304529"}`, "caller", "cpass"); status != 409 {
		t.Errorf("create while one plays: %d, want 409", status)
	}
	if run := createRun(t, ts, `{"game":"304529","stopPlaying":true}`); run.ID != "304529-r5" {
		t.Errorf("run: %+v", run)
	}
	if command := runner.command(); command != (replayCommand{Type: "stop", Run: "304524-r1"}) {
		t.Errorf("command: %+v", command)
	}
}

func TestReplayRunnerComesAndGoes(t *testing.T) {
	ts, _, _ := startReplayServer(t)
	// The phone is there first (its page was open when the runner or this server restarted).
	caller := dial(t, ts, "/caller/ws"+runQuery, "caller", "cpass")
	caller.expect("history")
	caller.expectReplay(false, "")
	runner := connectRunner(t, ts)
	if command := runner.command(); command != (replayCommand{Type: "start", Run: "304524-r1"}) {
		t.Fatalf("command: %+v", command)
	}
	runner.send(`{"type":"status","run":"304524-r1","state":"playing","puckDropInMs":-5000}`)
	caller.expectReplay(true, "playing")
	runner.ws.Close(websocket.StatusNormalClosure, "")
	caller.expectReplay(false, "playing") // the replay goes on without us
	if list := getReplays(t, ts); list.Linked || list.Playing != nil {
		t.Errorf("list with the runner gone: %+v", list)
	}
}

func TestOrdinaryGamesHearNothingOfReplays(t *testing.T) {
	ts, _, _ := startReplayServer(t)
	connectRunner(t, ts)
	caller := dial(t, ts, "/caller/ws"+gameQuery, "caller", "cpass")
	caller.expect("history")
	caller.send(goal(1))
	caller.expect("ack")
}

func TestNextRunIDIgnoresOtherLogs(t *testing.T) {
	_, dataDir, s := startReplayServer(t)
	for _, name := range []string{"304524.jsonl", "304524-r2.jsonl", "304524-r10.jsonl", "304529-r30.jsonl", "304524-rx.jsonl", "x"} {
		if err := os.WriteFile(filepath.Join(dataDir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if id, err := s.nextRunID(replayGame{ID: "304524", LastRun: 3}); err != nil || id != "304524-r11" {
		t.Errorf("next run: %q, %v", id, err)
	}
	if _, err := s.nextRunID(replayGame{ID: "a-game-id-of-thirty-characters"}); err == nil {
		t.Error("an id too long for a game was accepted")
	}
}
