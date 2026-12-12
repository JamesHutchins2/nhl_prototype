package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// ---------------------------------------------------------------- helpers shared by the tests

func startServer(t *testing.T) (*httptest.Server, string, *server) {
	t.Helper()
	dataDir := t.TempDir()
	s := newServer(dataDir, newAccount("caller", "caller", "cpass"), newAccount("trader", "trader", "tpass"))
	ts := httptest.NewServer(s.routes())
	t.Cleanup(ts.Close)
	return ts, dataDir, s
}

func get(t *testing.T, ts *httptest.Server, path, user, password string, cookie *http.Cookie) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("GET", ts.URL+path, nil)
	if user != "" {
		req.SetBasicAuth(user, password)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	return res
}

func post(t *testing.T, ts *httptest.Server, path, body, user, password string) (status int, responseBody string) {
	t.Helper()
	req, _ := http.NewRequest("POST", ts.URL+path, strings.NewReader(body))
	if user != "" {
		req.SetBasicAuth(user, password)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

type testSocket struct {
	t  *testing.T
	ws *websocket.Conn
}

func dial(t *testing.T, ts *httptest.Server, path, user, password string) *testSocket {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequest("GET", "/", nil)
	req.SetBasicAuth(user, password)
	header := http.Header{"Authorization": {req.Header.Get("Authorization")}}
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(ts.URL, "http")+path, &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		t.Fatalf("dial %s: %v", path, err)
	}
	t.Cleanup(func() { ws.CloseNow() })
	return &testSocket{t, ws}
}

func (s *testSocket) send(message string) {
	s.t.Helper()
	if err := s.ws.Write(context.Background(), websocket.MessageText, []byte(message)); err != nil {
		s.t.Fatal(err)
	}
}

// serverMessage holds the fields of every server -> client message.
type serverMessage struct {
	Type            string            `json:"type"`
	Seq             int64             `json:"seq"`
	Connected       bool              `json:"connected"`
	CallerConnected bool              `json:"callerConnected"`
	ResumedAfterSeq int64             `json:"resumedAfterSeq"`
	Events          []json.RawMessage `json:"events"`
	Event           json.RawMessage   `json:"event"`
}

// receive reads one message; an empty one after the timeout (which closes the connection: coder/websocket semantics).
func (s *testSocket) receive(timeout time.Duration) serverMessage {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	_, b, err := s.ws.Read(ctx)
	if err != nil {
		return serverMessage{}
	}
	var message serverMessage
	if err := json.Unmarshal(b, &message); err != nil {
		s.t.Fatalf("bad json %s: %v", b, err)
	}
	return message
}

func (s *testSocket) expect(messageType string) serverMessage {
	s.t.Helper()
	message := s.receive(2 * time.Second)
	if message.Type != messageType {
		s.t.Fatalf("want a %q message, got %+v", messageType, message)
	}
	return message
}

// testLogLine holds the fields of a log line (the game line or an event line).
type testLogLine struct {
	Game       *gameInfo `json:"game"`
	CreatedAt  int64     `json:"createdAt"`
	Seq        int64     `json:"seq"`
	Type       string    `json:"type"`
	Team       string    `json:"team"`
	Undoes     int64     `json:"undoes"`
	ReceivedAt int64     `json:"receivedAt"`
}

func parseLogLine(t *testing.T, b []byte) testLogLine {
	t.Helper()
	var line testLogLine
	if err := json.Unmarshal(b, &line); err != nil {
		t.Fatalf("bad log line %s: %v", b, err)
	}
	return line
}

func readLogLines(t *testing.T, dataDir, id string) []string {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(dataDir, id+".jsonl"))
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

// testState is a game state as the caller would send it.
func testState(safety, period string) string {
	safetyJSON := "null"
	if safety != "" {
		safetyJSON = `"` + safety + `"`
	}
	return `{"period":"` + period + `","safety":` + safetyJSON + `,"score":{"home":0,"away":0},"possession":null,` +
		`"delayedPenalty":{"home":false,"away":false},"potentialReview":false,"puckLive":false,` +
		`"goaliePulled":{"home":false,"away":false},` +
		`"shootout":{"shooter":null,"shotInProgress":false,"goals":{"home":0,"away":0}},"leftTeamInFirstPeriod":"away"}`
}

// stateEvent builds a caller event with the given state. extra holds the type's extra fields, e.g. `"team":"home"`.
func stateEvent(seq int64, eventType, extra, safety, period string) string {
	if extra != "" {
		extra += ","
	}
	return fmt.Sprintf(`{"seq":%d,"type":%q,%s"tappedAt":%d,"state":%s}`,
		seq, eventType, extra, 1765213456000+seq, testState(safety, period))
}

// event builds a caller event in P1 with no safety state yet.
func event(seq int64, eventType, extra string) string {
	return stateEvent(seq, eventType, extra, "", "P1")
}

func goal(seq int64) string { return event(seq, "goal", `"team":"home"`) }

const gameQuery = "?game=g1&home=ATL&away=BOS"

// waitUnloaded waits until the server has closed every game.
func waitUnloaded(t *testing.T, s *server) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		s.mu.Lock()
		loaded := len(s.games)
		s.mu.Unlock()
		if loaded == 0 {
			return
		}
	}
	t.Fatal("game still loaded")
}

// ---------------------------------------------------------------- tests

func TestAuth(t *testing.T) {
	ts, _, _ := startServer(t)
	if r := get(t, ts, "/caller/", "", "", nil); r.StatusCode != 401 || !strings.Contains(r.Header.Get("WWW-Authenticate"), `realm="caller"`) {
		t.Fatalf("no credentials: %d %q", r.StatusCode, r.Header.Get("WWW-Authenticate"))
	}
	if r := get(t, ts, "/caller/", "caller", "wrong", nil); r.StatusCode != 401 {
		t.Fatalf("wrong password: %d", r.StatusCode)
	}
	r := get(t, ts, "/caller/", "caller", "cpass", nil) // any route behind the login sets the cookie
	var cookie *http.Cookie
	for _, c := range r.Cookies() {
		if c.Name == "a_caller" {
			cookie = c
		}
	}
	if cookie == nil || !cookie.HttpOnly || cookie.MaxAge != cookieMaxAge || cookie.Path != "/" {
		t.Fatalf("cookie: %+v", cookie)
	}
	if r := get(t, ts, "/caller/nope.html", "", "", cookie); r.StatusCode != 404 {
		t.Fatalf("cookie only: %d", r.StatusCode)
	}
	if r := get(t, ts, "/trader/", "caller", "cpass", nil); r.StatusCode != 401 {
		t.Fatalf("caller credentials on the trader page: %d", r.StatusCode)
	}
	if r := get(t, ts, "/trader/", "", "", &http.Cookie{Name: "a_trader", Value: cookie.Value}); r.StatusCode != 401 {
		t.Fatalf("caller cookie on the trader page: %d", r.StatusCode)
	}
	if r := get(t, ts, "/trader/logs/", "trader", "tpass", nil); r.StatusCode != 200 {
		t.Fatalf("trader: %d", r.StatusCode)
	}
	if r := get(t, ts, "/healthz", "", "", nil); r.StatusCode != 200 {
		t.Fatalf("healthz: %d", r.StatusCode)
	}
	if r := get(t, ts, "/static/base.css", "", "", nil); r.StatusCode != 200 || r.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("static: %d", r.StatusCode)
	}
	if _, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(ts.URL, "http")+"/caller/ws"+gameQuery, nil); err == nil {
		t.Fatal("WebSocket without credentials accepted")
	}
}

func TestBadGameParams(t *testing.T) {
	ts, _, _ := startServer(t)
	for _, query := range []string{
		"?game=&home=ATL&away=BOS",
		"?game=a/b&home=ATL&away=BOS",
		"?game=g1&home=atl&away=BOS",
		"?game=g1&home=ATL&away=B",
		"?game=" + strings.Repeat("x", 33) + "&home=ATL&away=BOS",
		"?game=g1&home=ATL",
		"?g=g1&h=ATL&a=BOS", // the old parameter names
	} {
		if r := get(t, ts, "/caller/ws"+query, "caller", "cpass", nil); r.StatusCode != 400 {
			t.Errorf("caller %s: %d", query, r.StatusCode)
		}
		if r := get(t, ts, "/trader/ws"+query, "trader", "tpass", nil); r.StatusCode != 400 {
			t.Errorf("trader %s: %d", query, r.StatusCode)
		}
	}
}

func TestGameFlow(t *testing.T) {
	ts, dataDir, _ := startServer(t)

	trader := dial(t, ts, "/trader/ws"+gameQuery, "trader", "tpass")
	if history := trader.expect("history"); history.CallerConnected || history.Events == nil || len(history.Events) != 0 {
		t.Fatalf("trader history: %+v", history)
	}

	caller := dial(t, ts, "/caller/ws"+gameQuery, "caller", "cpass")
	if history := caller.expect("history"); !history.CallerConnected || len(history.Events) != 0 {
		t.Fatalf("caller history: %+v", history)
	}
	if status := trader.expect("caller_status"); !status.Connected {
		t.Fatal("caller should show as connected")
	}

	caller.send(event(1, "danger", ""))
	if ack := caller.expect("ack"); ack.Seq != 1 {
		t.Fatalf("ack %d", ack.Seq)
	}
	caller.send(goal(2))
	caller.expect("ack")
	caller.send(goal(2)) // a duplicate: acknowledged, not logged
	if ack := caller.expect("ack"); ack.Seq != 2 {
		t.Fatalf("duplicate ack %d", ack.Seq)
	}
	for _, invalid := range []string{
		event(3, "nonsense", ""),                            // unknown type
		event(3, "undo", ""),                                // undo without undoes
		event(3, "goal", ""),                                // goal without a team
		`{"seq":3,"type":"danger","tappedAt":1,"state":[]}`, // state not an object
		`{"seq":3,"type":"danger","tappedAt":1,"state":{"x":"` + strings.Repeat("x", maxStateBytes) + `"}}`, // state too big
		event(0, "danger", ""), // bad seq
		`not json`,
	} {
		caller.send(invalid)
	}
	caller.send(event(3, "undo", `"undoes":2`))
	if ack := caller.expect("ack"); ack.Seq != 3 { // the invalid events above got no ack
		t.Fatalf("ack after invalid events: %d", ack.Seq)
	}

	for _, want := range []struct {
		seq       int64
		eventType string
	}{{1, "danger"}, {2, "goal"}, {3, "undo"}} {
		line := parseLogLine(t, trader.expect("event").Event)
		if line.Seq != want.seq || line.Type != want.eventType || line.ReceivedAt == 0 {
			t.Fatalf("trader event: %+v", line)
		}
		if line.Type == "undo" && line.Undoes != 2 {
			t.Fatalf("undo: %+v", line)
		}
	}

	lateTrader := dial(t, ts, "/trader/ws"+gameQuery, "trader", "tpass")
	if history := lateTrader.expect("history"); !history.CallerConnected || len(history.Events) != 3 {
		t.Fatalf("late trader history: %d events", len(history.Events))
	}

	// On disk: the game line, then one line per event, fields in a fixed order.
	lines := readLogLines(t, dataDir, "g1")
	if len(lines) != 4 ||
		!strings.HasPrefix(lines[0], `{"game":{"id":"g1","home":"ATL","away":"BOS"},"createdAt":`) ||
		!strings.HasPrefix(lines[2], `{"seq":2,"type":"goal","team":"home","tappedAt":1765213456002,"receivedAt":`) ||
		!strings.Contains(lines[3], `"type":"undo","undoes":2,"tappedAt":`) ||
		!strings.Contains(lines[3], `,"state":{"period":"P1"`) {
		t.Fatalf("log file:\n%s", strings.Join(lines, "\n"))
	}
	if parseLogLine(t, []byte(lines[0])).CreatedAt == 0 {
		t.Fatal("game line without createdAt")
	}

	// The caller leaves: traders see it.
	caller.ws.Close(websocket.StatusNormalClosure, "")
	if status := trader.expect("caller_status"); status.Connected {
		t.Fatal("caller should show as gone")
	}

	// Log downloads.
	r := get(t, ts, "/trader/logs/", "trader", "tpass", nil)
	var ids []string
	json.NewDecoder(r.Body).Decode(&ids)
	if len(ids) != 1 || ids[0] != "g1" {
		t.Fatalf("log list: %v", ids)
	}
	r = get(t, ts, "/trader/logs/g1.jsonl", "trader", "tpass", nil)
	body, _ := io.ReadAll(r.Body)
	if r.StatusCode != 200 || r.Header.Get("Content-Type") != "application/x-ndjson" || string(body) != strings.Join(lines, "\n")+"\n" {
		t.Fatalf("log file download: %d %q", r.StatusCode, r.Header.Get("Content-Type"))
	}
	if r := get(t, ts, "/trader/logs/nope.jsonl", "trader", "tpass", nil); r.StatusCode != 404 {
		t.Fatalf("missing log: %d", r.StatusCode)
	}
	if r := get(t, ts, "/trader/logs/g1.jsonl", "", "", nil); r.StatusCode != 401 {
		t.Fatalf("log without login: %d", r.StatusCode)
	}
}

func TestReloadAfterCrash(t *testing.T) {
	ts, dataDir, s := startServer(t)
	caller := dial(t, ts, "/caller/ws"+gameQuery, "caller", "cpass")
	caller.expect("history")
	for seq := int64(1); seq <= 3; seq++ {
		caller.send(goal(seq))
		caller.expect("ack")
	}
	caller.ws.Close(websocket.StatusNormalClosure, "")
	waitUnloaded(t, s)

	// A crash mid-write leaves a partial last line.
	file, _ := os.OpenFile(filepath.Join(dataDir, "g1.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	file.WriteString(`{"seq":4,"type":"g`)
	file.Close()

	caller = dial(t, ts, "/caller/ws"+gameQuery, "caller", "cpass")
	if history := caller.expect("history"); len(history.Events) != 3 {
		t.Fatalf("history after reload: %d events", len(history.Events))
	}
	caller.send(goal(3)) // a duplicate of a reloaded event
	caller.expect("ack")
	caller.send(event(4, "safe", ""))
	caller.expect("ack")

	lines := readLogLines(t, dataDir, "g1")
	if len(lines) != 6 || lines[4] != `{"seq":4,"type":"g` || !strings.HasPrefix(lines[5], `{"seq":4,"type":"safe"`) {
		t.Fatalf("log after reload:\n%s", strings.Join(lines, "\n"))
	}
}

// Events arrive on both channels: HTTP alone works, either copy is acknowledged, a gap is refused.
func TestTwoChannels(t *testing.T) {
	ts, dataDir, s := startServer(t)

	if status, _ := post(t, ts, "/caller/event"+gameQuery, event(1, "danger", ""), "", ""); status != 401 {
		t.Fatalf("post without login: %d", status)
	}
	if status, _ := post(t, ts, "/caller/event"+gameQuery, event(1, "danger", ""), "trader", "tpass"); status != 401 {
		t.Fatalf("post as trader: %d", status)
	}
	if status, _ := post(t, ts, "/caller/event?game=g1&home=atl&away=BOS", event(1, "danger", ""), "caller", "cpass"); status != 400 {
		t.Fatalf("bad params: %d", status)
	}
	if status, _ := post(t, ts, "/caller/event"+gameQuery, event(1, "nonsense", ""), "caller", "cpass"); status != 400 {
		t.Fatalf("bad event: %d", status)
	}

	// HTTP only (no WebSocket open): logged, acknowledged, game closed afterwards.
	if status, body := post(t, ts, "/caller/event"+gameQuery, event(1, "danger", ""), "caller", "cpass"); status != 204 || body != "" {
		t.Fatalf("post 1: %d %s", status, body)
	}
	waitUnloaded(t, s)
	if status, _ := post(t, ts, "/caller/event"+gameQuery, goal(3), "caller", "cpass"); status != 409 {
		t.Fatalf("gap: %d", status)
	}

	trader := dial(t, ts, "/trader/ws"+gameQuery, "trader", "tpass")
	if history := trader.expect("history"); len(history.Events) != 1 {
		t.Fatalf("history after the post: %d events", len(history.Events))
	}
	caller := dial(t, ts, "/caller/ws"+gameQuery, "caller", "cpass")
	caller.expect("history")
	trader.expect("caller_status")

	// The same event on both channels: logged once, both acknowledged.
	caller.send(goal(2))
	if ack := caller.expect("ack"); ack.Seq != 2 {
		t.Fatalf("ack %d", ack.Seq)
	}
	if status, body := post(t, ts, "/caller/event"+gameQuery, goal(2), "caller", "cpass"); status != 204 || body != "" {
		t.Fatalf("duplicate post: %d %s", status, body)
	}
	// The HTTP copy of 4 overtakes the WebSocket copy of 3: 4 is refused, then accepted after 3.
	if status, _ := post(t, ts, "/caller/event"+gameQuery, event(4, "safe", ""), "caller", "cpass"); status != 409 {
		t.Fatalf("overtaking post: %d", status)
	}
	caller.send(event(4, "safe", "")) // also a gap on the WebSocket: no ack
	caller.send(goal(3))
	if ack := caller.expect("ack"); ack.Seq != 3 {
		t.Fatalf("ack %d", ack.Seq)
	}
	if status, body := post(t, ts, "/caller/event"+gameQuery, event(4, "safe", ""), "caller", "cpass"); status != 204 || body != "" {
		t.Fatalf("post 4: %d %s", status, body)
	}
	for _, seq := range []int64{2, 3, 4} {
		if line := parseLogLine(t, trader.expect("event").Event); line.Seq != seq {
			t.Fatalf("trader event %d, want %d", line.Seq, seq)
		}
	}

	if lines := readLogLines(t, dataDir, "g1"); len(lines) != 5 {
		t.Fatalf("%d log lines:\n%s", len(lines), strings.Join(lines, "\n"))
	}
}

// A caller reconnecting with afterSeq=<its highest acknowledged seq> gets only the newer events.
func TestResume(t *testing.T) {
	ts, _, _ := startServer(t)
	caller := dial(t, ts, "/caller/ws"+gameQuery, "caller", "cpass")
	caller.expect("history")
	for seq := int64(1); seq <= 5; seq++ {
		caller.send(goal(seq))
		caller.expect("ack")
	}
	for _, c := range []struct {
		afterSeq        string
		resumedAfterSeq int64
		events          int
		firstSeq        int64
	}{
		{"3", 3, 2, 4},  // events 4 and 5
		{"5", 5, 0, 0},  // up to date
		{"0", 0, 5, 1},  // everything
		{"9", 0, 5, 1},  // ahead of the log (the log was lost): everything
		{"-1", 0, 5, 1}, // junk: everything
		{"x", 0, 5, 1},
	} {
		resumed := dial(t, ts, "/caller/ws"+gameQuery+"&afterSeq="+c.afterSeq, "caller", "cpass")
		history := resumed.expect("history")
		if history.ResumedAfterSeq != c.resumedAfterSeq || len(history.Events) != c.events ||
			(c.firstSeq > 0 && parseLogLine(t, history.Events[0]).Seq != c.firstSeq) {
			t.Fatalf("afterSeq=%s: resumedAfterSeq %d, %d events", c.afterSeq, history.ResumedAfterSeq, len(history.Events))
		}
		resumed.ws.Close(websocket.StatusNormalClosure, "")
	}

	// The same over HTTP (used when the WebSocket can't connect).
	r := get(t, ts, "/caller/history"+gameQuery+"&afterSeq=3", "caller", "cpass", nil)
	var history serverMessage
	json.NewDecoder(r.Body).Decode(&history)
	if r.StatusCode != 200 || history.Type != "history" || history.ResumedAfterSeq != 3 || len(history.Events) != 2 ||
		r.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("HTTP history: %d %+v", r.StatusCode, history)
	}
	if r := get(t, ts, "/caller/history"+gameQuery, "trader", "tpass", nil); r.StatusCode != 401 {
		t.Fatalf("HTTP history as trader: %d", r.StatusCode)
	}

	// Traders always get everything.
	trader := dial(t, ts, "/trader/ws"+gameQuery+"&afterSeq=3", "trader", "tpass")
	if history := trader.expect("history"); history.ResumedAfterSeq != 0 || len(history.Events) != 5 {
		t.Fatalf("trader history: resumedAfterSeq %d, %d events", history.ResumedAfterSeq, len(history.Events))
	}
}
