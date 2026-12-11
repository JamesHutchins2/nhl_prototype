package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func setup(t *testing.T) (*httptest.Server, string) {
	ts, dir, _ := setupS(t)
	return ts, dir
}

func setupS(t *testing.T) (*httptest.Server, string, *server) {
	t.Helper()
	dir := t.TempDir()
	s := newServer(dir, newRole("caller", "caller", "cpass"), newRole("trader", "trader", "tpass"))
	ts := httptest.NewServer(s.routes())
	t.Cleanup(ts.Close)
	return ts, dir, s
}

func get(t *testing.T, ts *httptest.Server, path, user, pass string, cookie *http.Cookie) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("GET", ts.URL+path, nil)
	if user != "" {
		req.SetBasicAuth(user, pass)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

type wsConn struct {
	t *testing.T
	c *websocket.Conn
}

func dial(t *testing.T, ts *httptest.Server, path, user, pass string) *wsConn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h := http.Header{}
	req, _ := http.NewRequest("GET", "/", nil)
	req.SetBasicAuth(user, pass)
	h.Set("Authorization", req.Header.Get("Authorization"))
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(ts.URL, "http")+path, &websocket.DialOptions{HTTPHeader: h})
	if err != nil {
		t.Fatalf("dial %s: %v", path, err)
	}
	t.Cleanup(func() { c.CloseNow() })
	return &wsConn{t, c}
}

func (w *wsConn) send(s string) {
	w.t.Helper()
	if err := w.c.Write(context.Background(), websocket.MessageText, []byte(s)); err != nil {
		w.t.Fatal(err)
	}
}

type msg struct {
	K      string            `json:"k"`
	S      int64             `json:"s"`
	On     bool              `json:"on"`
	Caller bool              `json:"caller"`
	From   int64             `json:"from"`
	Ev     json.RawMessage   `json:"ev"`
	Evs    []json.RawMessage `json:"-"`
}

// recv reads one message (a timeout closes the connection: coder/websocket semantics).
func (w *wsConn) recv(timeout time.Duration) msg {
	w.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	_, b, err := w.c.Read(ctx)
	if err != nil {
		return msg{}
	}
	if n, err := strconv.ParseInt(string(b), 10, 64); err == nil {
		return msg{K: "num", S: n} // bare-seq ack
	}
	var m msg
	if err := json.Unmarshal(b, &m); err != nil {
		w.t.Fatalf("bad json %s: %v", b, err)
	}
	if m.K == "hist" {
		json.Unmarshal(m.Ev, &m.Evs)
	}
	return m
}

func (w *wsConn) expect(k string) msg {
	w.t.Helper()
	m := w.recv(2 * time.Second)
	if m.K != k {
		w.t.Fatalf("want %q, got %+v", k, m)
	}
	return m
}

type line struct {
	Meta *struct{ G, H, A string } `json:"meta"`
	S    int64                     `json:"s"`
	E    string                    `json:"e"`
	R    int64                     `json:"r"`
	X    *int64                    `json:"x"`
}

func parseLine(t *testing.T, b []byte) line {
	t.Helper()
	var l line
	if err := json.Unmarshal(b, &l); err != nil {
		t.Fatalf("bad line %s: %v", b, err)
	}
	return l
}

func ev(s int64, e string) string {
	return fmt.Sprintf(`{"s":%d,"e":%q,"t":%d,"z":{"p":"H","l":1,"h":0,"a":0,"f":""}}`, s, e, 1765213456000+s)
}

// tf is a text frame `s,e,t,x,z` (the current caller format).
func tf(s int64, e string) string {
	return fmt.Sprintf("%d,%s,%d,,H,1,1,0,0,0,0,", s, e, 1765213456000+s)
}

const q = "?g=g1&h=ATL&a=BOS"

func TestAuth(t *testing.T) {
	ts, _ := setup(t)
	if r := get(t, ts, "/caller/", "", "", nil); r.StatusCode != 401 || !strings.Contains(r.Header.Get("WWW-Authenticate"), `realm="caller"`) {
		t.Fatalf("no creds: %d %q", r.StatusCode, r.Header.Get("WWW-Authenticate"))
	}
	if r := get(t, ts, "/caller/", "caller", "wrong", nil); r.StatusCode != 401 {
		t.Fatalf("wrong pass: %d", r.StatusCode)
	}
	r := get(t, ts, "/caller/", "caller", "cpass", nil) // any authed route sets the cookie
	var ck *http.Cookie
	for _, c := range r.Cookies() {
		if c.Name == "a_caller" {
			ck = c
		}
	}
	if ck == nil || !ck.HttpOnly || ck.MaxAge != cookieMaxAge || ck.Path != "/" {
		t.Fatalf("cookie: %+v", ck)
	}
	if r := get(t, ts, "/caller/nope.html", "", "", ck); r.StatusCode != 404 {
		t.Fatalf("cookie only: %d", r.StatusCode)
	}
	if r := get(t, ts, "/trader/", "caller", "cpass", nil); r.StatusCode != 401 {
		t.Fatalf("caller creds on trader: %d", r.StatusCode)
	}
	if r := get(t, ts, "/trader/", "", "", &http.Cookie{Name: "a_trader", Value: ck.Value}); r.StatusCode != 401 {
		t.Fatalf("caller cookie on trader: %d", r.StatusCode)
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
	// WebSocket without creds is rejected.
	if _, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(ts.URL, "http")+"/caller/ws"+q, nil); err == nil {
		t.Fatal("ws without creds accepted")
	}
}

func TestBadParams(t *testing.T) {
	ts, _ := setup(t)
	for _, p := range []string{"?g=&h=ATL&a=BOS", "?g=a/b&h=ATL&a=BOS", "?g=g1&h=atl&a=BOS", "?g=g1&h=ATL&a=B",
		"?g=" + strings.Repeat("x", 33) + "&h=ATL&a=BOS", "?g=g1&h=ATL"} {
		if r := get(t, ts, "/caller/ws"+p, "caller", "cpass", nil); r.StatusCode != 400 {
			t.Errorf("%s: %d", p, r.StatusCode)
		}
		if r := get(t, ts, "/trader/ws"+p, "trader", "tpass", nil); r.StatusCode != 400 {
			t.Errorf("trader %s: %d", p, r.StatusCode)
		}
	}
}

func TestGameFlow(t *testing.T) {
	ts, dir := setup(t)

	tr := dial(t, ts, "/trader/ws"+q, "trader", "tpass")
	h := tr.expect("hist")
	if h.Caller || len(h.Evs) != 1 || parseLine(t, h.Evs[0]).Meta == nil {
		t.Fatalf("trader hist: %+v", h)
	}

	ca := dial(t, ts, "/caller/ws"+q, "caller", "cpass")
	h = ca.expect("hist")
	m := parseLine(t, h.Evs[0])
	if !h.Caller || len(h.Evs) != 1 || m.Meta == nil || m.Meta.G != "g1" || m.Meta.H != "ATL" || m.Meta.A != "BOS" || m.R == 0 {
		t.Fatalf("caller hist: %+v %+v", h, m)
	}
	if on := tr.expect("caller"); !on.On {
		t.Fatal("caller on")
	}

	ca.send(ev(1, "H"))
	if a := ca.expect("ack"); a.S != 1 {
		t.Fatalf("ack %d", a.S)
	}
	ca.send(ev(2, "GH"))
	ca.expect("ack")
	ca.send(ev(2, "GH")) // duplicate: acked, not logged
	if a := ca.expect("ack"); a.S != 2 {
		t.Fatalf("dup ack %d", a.S)
	}
	ca.send(ev(3, "ZZ"))                                                          // invalid code
	ca.send(`{"s":3,"e":"U","t":1,"z":{}}`)                                       // U without x
	ca.send(`{"s":3,"e":"H","t":1,"z":[]}`)                                       // z not an object
	ca.send(`{"s":3,"e":"H","t":1,"z":{"q":"` + strings.Repeat("x", 200) + `"}}`) // z too big
	ca.send(`{"s":0,"e":"H","t":1,"z":{}}`)                                       // bad seq
	ca.send(`not json`)
	ca.send(`{"s":3,"e":"U","t":1765213456999,"x":2,"z":{"p":"H","l":1,"h":0,"a":0,"f":""}}`)
	if a := ca.expect("ack"); a.S != 3 { // invalid events above got no ack
		t.Fatalf("ack after invalid: %d", a.S)
	}

	for _, want := range []struct {
		s int64
		e string
	}{{1, "H"}, {2, "GH"}, {3, "U"}} {
		l := parseLine(t, tr.expect("ev").Ev)
		if l.S != want.s || l.E != want.e || l.R == 0 {
			t.Fatalf("trader ev: %+v", l)
		}
		if l.E == "U" && (l.X == nil || *l.X != 2) {
			t.Fatalf("undo x: %+v", l)
		}
	}

	late := dial(t, ts, "/trader/ws"+q, "trader", "tpass")
	if h := late.expect("hist"); !h.Caller || len(h.Evs) != 4 {
		t.Fatalf("late hist: %d", len(h.Evs))
	}

	// On disk: meta + one line per event, with stable field order.
	b, _ := os.ReadFile(filepath.Join(dir, "g1.jsonl"))
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[0], `{"meta":{"g":"g1","h":"ATL","a":"BOS"},"r":`) ||
		!strings.HasPrefix(lines[2], `{"s":2,"e":"GH","t":1765213456002,"r":`) || !strings.Contains(lines[3], `,"x":2,"z":{`) {
		t.Fatalf("log file:\n%s", b)
	}

	// Caller disconnects: traders see caller off.
	ca.c.Close(websocket.StatusNormalClosure, "")
	if off := tr.expect("caller"); off.On {
		t.Fatal("caller off")
	}

	// Logs endpoints.
	r := get(t, ts, "/trader/logs/", "trader", "tpass", nil)
	var ids []string
	json.NewDecoder(r.Body).Decode(&ids)
	if len(ids) != 1 || ids[0] != "g1" {
		t.Fatalf("logs list: %v", ids)
	}
	r = get(t, ts, "/trader/logs/g1.jsonl", "trader", "tpass", nil)
	body, _ := io.ReadAll(r.Body)
	if r.StatusCode != 200 || r.Header.Get("Content-Type") != "application/x-ndjson" || string(body) != string(b) {
		t.Fatalf("log file: %d %q", r.StatusCode, r.Header.Get("Content-Type"))
	}
	if r := get(t, ts, "/trader/logs/nope.jsonl", "trader", "tpass", nil); r.StatusCode != 404 {
		t.Fatalf("missing log: %d", r.StatusCode)
	}
	if r := get(t, ts, "/trader/logs/g1.jsonl", "", "", nil); r.StatusCode != 401 {
		t.Fatalf("log unauth: %d", r.StatusCode)
	}
}

func TestReload(t *testing.T) {
	ts, dir, srv := setupS(t)
	ca := dial(t, ts, "/caller/ws"+q, "caller", "cpass")
	ca.expect("hist")
	for s := int64(1); s <= 3; s++ {
		ca.send(ev(s, "GH"))
		ca.expect("ack")
	}
	ca.c.Close(websocket.StatusNormalClosure, "")
	waitEvicted(t, srv)

	// Simulate a crash mid-write: partial trailing line.
	f, _ := os.OpenFile(filepath.Join(dir, "g1.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"s":4,"e":"B`)
	f.Close()

	ca = dial(t, ts, "/caller/ws"+q, "caller", "cpass")
	if h := ca.expect("hist"); len(h.Evs) != 4 {
		t.Fatalf("reloaded hist: %d", len(h.Evs))
	}
	ca.send(ev(3, "GH")) // duplicate of a reloaded event
	ca.expect("ack")
	ca.send(ev(4, "D0"))
	ca.expect("ack")

	b, _ := os.ReadFile(filepath.Join(dir, "g1.jsonl"))
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	if len(lines) != 6 || lines[4] != `{"s":4,"e":"B` || !strings.HasPrefix(lines[5], `{"s":4,"e":"D0"`) {
		t.Fatalf("log after reload:\n%s", b)
	}
}

// waitEvicted waits until the server has dropped the game from memory.
func waitEvicted(t *testing.T, s *server) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		n := len(s.games)
		s.mu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("game not evicted")
}

func post(t *testing.T, ts *httptest.Server, path, body, user, pass string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", ts.URL+path, strings.NewReader(body))
	if user != "" {
		req.SetBasicAuth(user, pass)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// Events arrive on both channels: HTTP alone works, either copy is acked, a gap is refused.
func TestRedundantPost(t *testing.T) {
	ts, dir, srv := setupS(t)

	if c, _ := post(t, ts, "/caller/ev"+q, tf(1, "H"), "", ""); c != 401 {
		t.Fatalf("unauth post: %d", c)
	}
	if c, _ := post(t, ts, "/caller/ev"+q, tf(1, "H"), "trader", "tpass"); c != 401 {
		t.Fatalf("trader post: %d", c)
	}
	if c, _ := post(t, ts, "/caller/ev?g=g1&h=atl&a=BOS", tf(1, "H"), "caller", "cpass"); c != 400 {
		t.Fatalf("bad params: %d", c)
	}
	if c, _ := post(t, ts, "/caller/ev"+q, tf(1, "ZZ"), "caller", "cpass"); c != 400 {
		t.Fatalf("bad event: %d", c)
	}

	// HTTP only (no WebSocket open): logged, acked, game evicted afterwards.
	if c, b := post(t, ts, "/caller/ev"+q, tf(1, "H"), "caller", "cpass"); c != 204 || b != "" {
		t.Fatalf("post 1: %d %s", c, b)
	}
	waitEvicted(t, srv)
	if c, _ := post(t, ts, "/caller/ev"+q, tf(3, "GH"), "caller", "cpass"); c != 409 {
		t.Fatalf("gap: %d", c)
	}

	tr := dial(t, ts, "/trader/ws"+q, "trader", "tpass")
	if h := tr.expect("hist"); len(h.Evs) != 2 {
		t.Fatalf("hist after post: %d", len(h.Evs))
	}
	ca := dial(t, ts, "/caller/ws"+q, "caller", "cpass")
	ca.expect("hist")
	tr.expect("caller")

	// Same frame on both channels: logged once, both acked.
	ca.send(tf(2, "GH"))
	if a := ca.expect("num"); a.S != 2 {
		t.Fatalf("ack %d", a.S)
	}
	if c, b := post(t, ts, "/caller/ev"+q, tf(2, "GH"), "caller", "cpass"); c != 204 || b != "" {
		t.Fatalf("dup post: %d %s", c, b)
	}
	// HTTP copy of 4 overtakes the WebSocket copy of 3: 4 is refused, then accepted after 3.
	if c, _ := post(t, ts, "/caller/ev"+q, tf(4, "D0"), "caller", "cpass"); c != 409 {
		t.Fatalf("overtaking post: %d", c)
	}
	ca.send(tf(4, "D0")) // also a gap on the WebSocket: no ack
	ca.send(tf(3, "GH"))
	if a := ca.expect("num"); a.S != 3 {
		t.Fatalf("ack %d", a.S)
	}
	if c, b := post(t, ts, "/caller/ev"+q, tf(4, "D0"), "caller", "cpass"); c != 204 || b != "" {
		t.Fatalf("post 4: %d %s", c, b)
	}
	for _, s := range []int64{2, 3, 4} {
		if l := parseLine(t, tr.expect("ev").Ev); l.S != s {
			t.Fatalf("trader ev %d, want %d", l.S, s)
		}
	}

	b, _ := os.ReadFile(filepath.Join(dir, "g1.jsonl"))
	if n := strings.Count(string(b), "\n"); n != 5 {
		t.Fatalf("log lines %d:\n%s", n, b)
	}
}

// Text frames: validation, bare acks, z logged as an opaque JSON string.
func TestTextFrame(t *testing.T) {
	ts, dir := setup(t)
	ca := dial(t, ts, "/caller/ws"+q, "caller", "cpass")
	ca.expect("hist")
	for _, bad := range []string{
		"1,ZZ,5,,H,0,1,0,0,0,0,",              // bad code
		"1,H,5,,",                             // empty z
		"1,H,5,H,0,1,0,0,0,0,",                // too few fields: z would start at x
		"0,H,5,,H,0,1,0,0,0,0,",               // bad seq
		"1,H,x,,H,0,1,0,0,0,0,",               // bad time
		"1,U,5,,H,0,1,0,0,0,0,",               // U without x
		"1,H,5,1,H,0,1,0,0,0,0,",              // x on a non-U
		"1,H,5,,H" + strings.Repeat("x", 200), // z too big
		"1,H,5,,\xff",                         // not UTF-8
	} {
		ca.send(bad)
	}
	ca.send("1,H,1765213456001,,H,0,1,0,0,0,0,")
	ca.send(`2,U,1765213456002,1,"q",0,1,0,0,0,0,`) // z is opaque, quotes are escaped in the log
	for _, want := range []int64{1, 2} {
		if a := ca.expect("num"); a.S != want { // the invalid frames got no ack
			t.Fatalf("ack %d, want %d", a.S, want)
		}
	}
	b, _ := os.ReadFile(filepath.Join(dir, "g1.jsonl"))
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[1], `{"s":1,"e":"H","t":1765213456001,"r":`) ||
		!strings.HasSuffix(lines[1], `,"z":"H,0,1,0,0,0,0,"}`) || !strings.HasSuffix(lines[2], `,"x":1,"z":"\"q\",0,1,0,0,0,0,"}`) {
		t.Fatalf("log:\n%s", b)
	}
}

// A caller reconnecting with since=<acked> gets only the newer lines.
func TestResume(t *testing.T) {
	ts, _ := setup(t)
	ca := dial(t, ts, "/caller/ws"+q, "caller", "cpass")
	ca.expect("hist")
	for s := int64(1); s <= 5; s++ {
		ca.send(tf(s, "GH"))
		ca.expect("num")
	}
	for _, c := range []struct {
		since    string
		from     int64
		n        int
		firstSeq int64
	}{
		{"3", 3, 2, 4},  // lines 4, 5
		{"5", 5, 0, 0},  // up to date
		{"0", 0, 6, 0},  // full (meta + 5)
		{"9", 0, 6, 0},  // ahead of the log (log lost): full
		{"-1", 0, 6, 0}, // junk: full
		{"x", 0, 6, 0},
	} {
		c2 := dial(t, ts, "/caller/ws"+q+"&since="+c.since, "caller", "cpass")
		h := c2.expect("hist")
		if h.From != c.from || len(h.Evs) != c.n || (c.firstSeq > 0 && parseLine(t, h.Evs[0]).S != c.firstSeq) {
			t.Fatalf("since=%s: from %d, %d lines", c.since, h.From, len(h.Evs))
		}
		c2.c.Close(websocket.StatusNormalClosure, "")
	}
	// Same over HTTP (used when the WebSocket can't connect).
	r := get(t, ts, "/caller/hist"+q+"&since=3", "caller", "cpass", nil)
	var hh msg
	json.NewDecoder(r.Body).Decode(&hh)
	json.Unmarshal(hh.Ev, &hh.Evs)
	if r.StatusCode != 200 || hh.K != "hist" || hh.From != 3 || len(hh.Evs) != 2 || r.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("http hist: %d %+v", r.StatusCode, hh)
	}
	if r := get(t, ts, "/caller/hist"+q, "trader", "tpass", nil); r.StatusCode != 401 {
		t.Fatalf("http hist as trader: %d", r.StatusCode)
	}
	// Traders always get the whole log.
	tr := dial(t, ts, "/trader/ws"+q+"&since=3", "trader", "tpass")
	if h := tr.expect("hist"); h.From != 0 || len(h.Evs) != 6 {
		t.Fatalf("trader hist: from %d, %d lines", h.From, len(h.Evs))
	}
}

// ubiqEv builds one Ubiq /event entry (participants: away first, by priority).
func ubiqEv(id int64, comp string, start time.Time, state, away, home string, rot int64) map[string]any {
	return map[string]any{
		"id": id, "competition": map[string]any{"name": comp}, "state": state, "rotationNumber": rot,
		"startTime":    start.UTC().Format("2006-01-02T15:04:05.0000000Z"),
		"participants": []map[string]any{{"priority": 2, "shortName": home}, {"priority": 1, "shortName": away}},
	}
}

func TestScheduleGames(t *testing.T) {
	at := func(s string) time.Time { v, _ := time.ParseInLocation("2006-01-02 15:04", s, eastern); return v }
	var evs []ubiqEvent
	b, _ := json.Marshal([]map[string]any{
		ubiqEv(3, "NHL", at("2026-12-10 21:07"), "PENDING", "NAS", "VAN", 43),
		ubiqEv(1, "NHL", at("2026-12-10 19:07"), "PENDING", "VGK", "OTT", 29),
		ubiqEv(2, "NHL", at("2026-12-10 19:07"), "PENDING", "ANA", "MTL", 27),
		ubiqEv(4, "NHL", at("2026-12-09 19:07"), "FINAL", "DET", "NJD", 21),   // yesterday, over
		ubiqEv(5, "NHL", at("2026-12-09 22:37"), "STARTED", "SJS", "LAK", 25), // yesterday, still on
		ubiqEv(6, "NHL", at("2026-12-11 19:07"), "PENDING", "BOS", "TAM", 33), // tomorrow
		ubiqEv(7, "American Hockey League", at("2026-12-10 19:00"), "PENDING", "Utica Comets", "Laval Rocket", 1),
		ubiqEv(8, "NHL", at("2026-12-10 19:00"), "PENDING", "Bad Name", "OTT", 9), // not a team code
	})
	if err := json.Unmarshal(b, &evs); err != nil {
		t.Fatal(err)
	}
	evs = append(evs, ubiqEvent{ID: 9, StartTime: "garbage"})
	got := scheduleGames(evs, "2026-12-10")
	var ids []string
	for _, g := range got {
		ids = append(ids, g.ID)
	}
	if strings.Join(ids, ",") != "5,2,1,3" {
		t.Fatalf("ids %v", ids)
	}
	if g := got[1]; g.H != "MTL" || g.A != "ANA" || g.St != "PENDING" || g.Rot != 27 || g.T != at("2026-12-10 19:07").UnixMilli() {
		t.Fatalf("game %+v", g)
	}
}

func TestSchedule(t *testing.T) {
	ts, _, s := setupS(t)
	if r := get(t, ts, "/caller/schedule", "caller", "cpass", nil); r.StatusCode != 503 {
		t.Fatalf("unconfigured: %d", r.StatusCode)
	}
	now := time.Now().In(eastern)
	var gotQuery url.Values
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "uu" || p != "up" {
			w.WriteHeader(401)
			return
		}
		gotQuery = r.URL.Query()
		json.NewEncoder(w).Encode([]map[string]any{ubiqEv(319527, "NHL", now, "PENDING", "VGK", "OTT", 27)})
	}))
	defer up.Close()
	s.ubiq.url, s.ubiq.user, s.ubiq.pass = up.URL+"/event/", "uu", "up"

	if r := get(t, ts, "/caller/schedule", "", "", nil); r.StatusCode != 401 {
		t.Fatalf("no auth: %d", r.StatusCode)
	}
	for _, p := range []string{"/caller/schedule", "/trader/schedule"} {
		user, pass := "caller", "cpass"
		if strings.HasPrefix(p, "/trader") {
			user, pass = "trader", "tpass"
		}
		r := get(t, ts, p, user, pass, nil)
		var d struct {
			Date  string
			Games []schedGame
		}
		if r.StatusCode != 200 || json.NewDecoder(r.Body).Decode(&d) != nil {
			t.Fatalf("%s: %d", p, r.StatusCode)
		}
		if d.Date != now.Format(time.DateOnly) || len(d.Games) != 1 || d.Games[0].ID != "319527" || d.Games[0].H != "OTT" || d.Games[0].A != "VGK" {
			t.Fatalf("%s: %+v", p, d)
		}
	}
	if gotQuery.Get("from") != now.AddDate(0, 0, -1).Format(time.DateOnly) || gotQuery.Get("to") != now.AddDate(0, 0, 2).Format(time.DateOnly) || gotQuery.Get("sport") != "hockey" {
		t.Fatalf("query %v", gotQuery)
	}

	s.ubiq.pass = "wrong"
	if r := get(t, ts, "/caller/schedule", "caller", "cpass", nil); r.StatusCode != 502 {
		t.Fatalf("upstream 401: %d", r.StatusCode)
	}
}
