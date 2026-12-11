package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Azure/go-ntlmssp"
)

// safetyServer stands in for Ubiq's liveSafety endpoint: it checks each
// request and passes its body on. fail = how many first requests get a 503.
func safetyServer(t *testing.T, fail int32) (<-chan safetyMsg, *safetyFeed) {
	got := make(chan safetyMsg, 100)
	var n atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "uu" || p != "pp" || r.Method != "POST" ||
			r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("bad request: %s auth=%v", r.Method, ok)
		}
		if n.Add(1) <= fail {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		b, _ := io.ReadAll(r.Body)
		var m safetyMsg
		if err := json.Unmarshal(b, &m); err != nil {
			t.Errorf("bad body %s: %v", b, err)
		}
		got <- m
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(ts.Close)
	f := newSafetyFeed(ts.URL, "uu", "pp")
	f.client = &http.Client{Timeout: 5 * time.Second} // this fake server takes Basic; NTLM: TestSafetyNTLM
	f.retryWait = time.Millisecond
	safety = f
	t.Cleanup(func() { safety = nil })
	return got, f
}

// expectSafe reads the next messages and checks their `safe` values, then that nothing more comes.
func expectSafe(t *testing.T, got <-chan safetyMsg, id int64, want ...bool) {
	t.Helper()
	for i, w := range want {
		select {
		case m := <-got:
			if m.EventID != id || m.Safe != w || m.SentBy != safetySentBy {
				t.Fatalf("message %d = %+v, want eventId %d safe %t", i, m, id, w)
			}
			if _, err := time.Parse(time.RFC3339Nano, m.SentAt); err != nil || !strings.HasSuffix(m.SentAt, "Z") {
				t.Fatalf("sentAt %q", m.SentAt)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("message %d (safe %t) never came", i, w)
		}
	}
	select {
	case m := <-got:
		t.Fatalf("unexpected message %+v", m)
	case <-time.After(100 * time.Millisecond):
	}
}

// frame builds a caller text frame; d and q go into z ("p,d,q,h,a,…").
func frame(t *testing.T, s int64, e, x, d, q string) inEvent {
	t.Helper()
	ev, _, ok := parseEvent([]byte(fmtFrame(s, e, x, d, q)))
	if !ok {
		t.Fatalf("bad frame %s", fmtFrame(s, e, x, d, q))
	}
	return ev
}

func fmtFrame(s int64, e, x, d, q string) string {
	return strings.Join([]string{itoa(s), e, "1765213456123", x, "", d, q, "0,0,,0,0,,,0,0,"}, ",")
}

func itoa(n int64) string { b, _ := json.Marshal(n); return string(b) }

func TestDangerOf(t *testing.T) {
	for z, want := range map[string]struct {
		d string
		q int
	}{
		`",D,2,3,1,,0,0,,,0,0,"`: {"D", 2},
		`",S,4,0,0,,0,0,,,0"`:    {"S", 4},
		`",,1,0,0,,0,0,,,0"`:     {"", 1},
		`""`:                     {"", 0},
		`{"p":"","d":"S","q":3}`: {"S", 3},
		`{"p":"H","d":"","q":4}`: {"", 4},
	} {
		if d, q := dangerOf(json.RawMessage(z)); d != want.d || q != want.q {
			t.Errorf("dangerOf(%s) = %q, %d; want %q, %d", z, d, q, want.d, want.q)
		}
	}
}

func TestLiveSafety(t *testing.T) {
	got, _ := safetyServer(t, 0)
	dir := t.TempDir()
	g, err := loadGame(dir, "12345", "ATL", "BOS")
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range []inEvent{
		frame(t, 1, "LA", "", "", "1"),     // no danger state yet: nothing
		frame(t, 2, "D1", "", "D", "1"),    // DANGER
		frame(t, 3, "GH", "", "D", "1"),    // goal in regulation sets DANGER again: sent though unchanged
		frame(t, 4, "D0", "", "S", "1"),    // SAFE
		frame(t, 5, "D0", "", "S", "1"),    // SAFE again: sent
		frame(t, 6, "PL1", "", "S", "1"),   // not a danger event: nothing
		frame(t, 7, "U", "6", "S", "1"),    // undo, state unchanged: nothing
		frame(t, 8, "U", "5", "S", "1"),    // undo, state unchanged: nothing
		frame(t, 9, "U", "4", "D", "1"),    // undo of SAFE: back to DANGER, sent
		frame(t, 10, "Q4", "", "D", "4"),   // period change: nothing
		frame(t, 11, "GA", "", "D", "4"),   // goal in OT does not set danger: nothing
		frame(t, 12, "DPA1", "", "D", "4"), // nor does a delayed penalty in OT
	} {
		if err := g.event(ev); err != nil {
			t.Fatal(err)
		}
	}
	g.event(frame(t, 2, "D0", "", "S", "1")) // duplicate seq: not logged, not sent
	expectSafe(t, got, 12345, false, false, true, true, false)
	g.f.Close()

	// A reloaded log keeps the state: an undo that does not change it sends nothing.
	g, err = loadGame(dir, "12345", "ATL", "BOS")
	if err != nil {
		t.Fatal(err)
	}
	defer g.f.Close()
	if g.d != "D" {
		t.Fatalf("reloaded d = %q", g.d)
	}
	g.event(frame(t, 13, "U", "12", "D", "4"))
	g.event(frame(t, 14, "Q3", "", "D", "3"))
	g.event(frame(t, 15, "DPH1", "", "D", "3"))
	expectSafe(t, got, 12345, false)
}

func TestLiveSafetyDemoGame(t *testing.T) {
	got, _ := safetyServer(t, 0)
	g, err := loadGame(t.TempDir(), "test", "HOM", "AWY")
	if err != nil {
		t.Fatal(err)
	}
	defer g.f.Close()
	g.event(frame(t, 1, "D1", "", "D", "1"))
	expectSafe(t, got, 0) // not a Ubiq event id: nothing sent
}

func TestLiveSafetyRetryInOrder(t *testing.T) {
	got, f := safetyServer(t, 2) // the first 2 requests fail, the 3rd attempt gets through
	f.send(7, false)
	f.send(7, true)
	f.send(7, false)
	expectSafe(t, got, 7, false, true, false)
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.queues) != 0 {
		t.Fatalf("queues left: %v", f.queues)
	}
}

func TestLiveSafetyGivesUp(t *testing.T) {
	got, f := safetyServer(t, safetyAttempts) // every attempt of the 1st message fails
	f.send(7, false)
	f.send(7, true)
	expectSafe(t, got, 7, true)
}

// TestSafetyNTLM: the real client answers an NTLM challenge with an NTLM
// negotiate message and never sends the credentials as Basic auth.
func TestSafetyNTLM(t *testing.T) {
	var negotiated atomic.Bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a := r.Header.Get("Authorization")
		switch {
		case strings.HasPrefix(a, "Basic "):
			t.Errorf("credentials sent as Basic auth")
		case strings.HasPrefix(a, "NTLM "):
			msg, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(a, "NTLM "))
			if err != nil || len(msg) < 12 || string(msg[:8]) != "NTLMSSP\x00" || msg[8] != 1 {
				t.Errorf("not an NTLM negotiate message: %q", a)
			}
			negotiated.Store(true)
			w.WriteHeader(http.StatusForbidden) // end the handshake here
			return
		}
		w.Header().Set("WWW-Authenticate", "NTLM")
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer ts.Close()
	f := newSafetyFeed(ts.URL, "uu", "pp")
	if _, err := f.post(1, true); err == nil || !negotiated.Load() {
		t.Fatalf("err = %v, negotiated = %t", err, negotiated.Load())
	}
}

// TestSafetyHTTP1: NTLM must run over HTTP/1.1, so the client offers only
// http/1.1 and gets HTTP/1.1 even from a server that prefers HTTP/2.
func TestSafetyHTTP1(t *testing.T) {
	var proto atomic.Value
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proto.Store(r.Proto)
		w.WriteHeader(http.StatusNoContent)
	}))
	ts.EnableHTTP2 = true
	ts.StartTLS()
	defer ts.Close()
	c := ntlmClient(5 * time.Second)
	tr := c.Transport.(ntlmssp.Negotiator).RoundTripper.(*http.Transport)
	tr.TLSClientConfig.RootCAs = ts.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	resp, err := c.Post(ts.URL, "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if p, _ := proto.Load().(string); p != "HTTP/1.1" {
		t.Fatalf("proto = %q, want HTTP/1.1", p)
	}
}

// keepAliveServer stands in for Ubiq's /liveSafety/keepAliveEvent and passes
// each message on; the feed sends to it every 30ms.
func keepAliveServer(t *testing.T) <-chan keepAliveMsg {
	got := make(chan keepAliveMsg, 1000)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/liveSafety/keepAliveEvent" || r.Method != "POST" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		var m keepAliveMsg
		b, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(b, &m); err != nil || m.SentBy != safetySentBy || !strings.HasSuffix(m.SentAt, "Z") {
			t.Errorf("bad keep-alive %s", b)
		}
		got <- m
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(ts.Close)
	f := newSafetyFeed(ts.URL+"/liveSafety", "uu", "pp")
	f.client = &http.Client{Timeout: 5 * time.Second}
	f.keepAliveEvery = 30 * time.Millisecond
	safety = f
	t.Cleanup(func() { safety = nil })
	return got
}

// count drains got for d and returns how many messages came, all for id.
func count(t *testing.T, got <-chan keepAliveMsg, id int64, d time.Duration) int {
	t.Helper()
	n, end := 0, time.After(d)
	for {
		select {
		case m := <-got:
			if m.EventID != id {
				t.Fatalf("keep-alive for %d, want %d", m.EventID, id)
			}
			n++
		case <-end:
			return n
		}
	}
}

func TestKeepAlive(t *testing.T) {
	got := keepAliveServer(t)
	ts, _, s := setupS(t)

	// A trader alone, or a caller on the demo game: no keep-alive.
	tr := dial(t, ts, "/trader/ws?g=12345&h=ATL&a=BOS", "trader", "tpass")
	demo := dial(t, ts, "/caller/ws?g=test&h=HOM&a=AWY", "caller", "cpass")
	if n := count(t, got, 12345, 150*time.Millisecond); n != 0 {
		t.Fatalf("%d keep-alives without a caller", n)
	}
	demo.c.CloseNow()

	// A caller connects: one at once, then every 30ms.
	c := dial(t, ts, "/caller/ws?g=12345&h=ATL&a=BOS", "caller", "cpass")
	if n := count(t, got, 12345, 200*time.Millisecond); n < 3 {
		t.Fatalf("%d keep-alives in 200ms with a caller, want several", n)
	}

	// The caller leaves (the trader stays): they stop.
	c.c.CloseNow()
	time.Sleep(100 * time.Millisecond)
	count(t, got, 12345, 0) // drain the ones sent while it was closing
	if n := count(t, got, 12345, 150*time.Millisecond); n != 0 {
		t.Fatalf("%d keep-alives after the caller left", n)
	}
	s.mu.Lock()
	g := s.games["12345"]
	s.mu.Unlock()
	if g == nil {
		t.Fatal("game unloaded while the trader is connected")
	}
	g.mu.Lock()
	ka := g.ka
	g.mu.Unlock()
	if ka != nil {
		t.Fatal("keep-alive sender still set")
	}
	tr.c.CloseNow()
}

// TestCallerPing: with a keep-alive shorter than the usual ping, a caller's
// WebSocket is pinged at the keep-alive rate (at least 1s apart).
func TestCallerPing(t *testing.T) {
	if e, to := callerPing(); e != pingInterval || to != pingInterval {
		t.Fatalf("no feed: %v, %v", e, to)
	}
	safety = &safetyFeed{keepAliveEvery: 3 * time.Second}
	defer func() { safety = nil }()
	if e, to := callerPing(); e != 3*time.Second || to != 5*time.Second {
		t.Fatalf("3s keep-alive: %v, %v", e, to)
	}
	safety.keepAliveEvery = 100 * time.Millisecond
	if e, _ := callerPing(); e != time.Second {
		t.Fatalf("100ms keep-alive: ping every %v, want 1s", e)
	}
}

// TestLiveSafetyOnConnect: when a game's caller count goes 0 -> 1 (a caller
// connects, or reconnects after a drop or a server restart), the danger state
// in force is sent again, since Ubiq may have moved on while it heard nothing.
// A 2nd caller, a trader, an empty state or the demo game send nothing.
func TestLiveSafetyOnConnect(t *testing.T) {
	got, _ := safetyServer(t, 0)
	ts, _, s := setupS(t)
	const path = "/caller/ws?g=12345&h=ATL&a=BOS"

	c := dial(t, ts, path, "caller", "cpass") // empty log, no state yet: nothing
	c.expect("hist")
	expectSafe(t, got, 12345)
	c.send(fmtFrame(1, "D1", "", "D", "1"))
	c.expect("num")
	c.send(fmtFrame(2, "D0", "", "S", "1"))
	c.expect("num")
	expectSafe(t, got, 12345, false, true)

	// A 2nd caller and a trader while the caller is connected: nothing.
	c2 := dial(t, ts, path, "caller", "cpass")
	c2.expect("hist")
	tr := dial(t, ts, "/trader/ws?g=12345&h=ATL&a=BOS", "trader", "tpass")
	tr.expect("hist")
	expectSafe(t, got, 12345)

	// Both callers drop (the trader keeps the game loaded), one reconnects: SAFE again.
	c.c.CloseNow()
	c2.c.CloseNow()
	waitCallers(t, s, "12345", 0)
	c = dial(t, ts, path, "caller", "cpass")
	c.expect("hist")
	expectSafe(t, got, 12345, true)

	// Everyone leaves (game unloaded, as after a restart), the caller comes back: read from the log, sent.
	c.c.CloseNow()
	tr.c.CloseNow()
	waitEvicted(t, s)
	c = dial(t, ts, path, "caller", "cpass")
	c.expect("hist")
	expectSafe(t, got, 12345, true)

	// The demo game is not a Ubiq event.
	demo := dial(t, ts, "/caller/ws?g=test&h=HOM&a=AWY", "caller", "cpass")
	demo.expect("hist")
	demo.send(fmtFrame(1, "D1", "", "D", "1"))
	demo.expect("num")
	demo.c.CloseNow()
	waitCallers(t, s, "test", 0)
	demo = dial(t, ts, "/caller/ws?g=test&h=HOM&a=AWY", "caller", "cpass")
	demo.expect("hist")
	expectSafe(t, got, 12345)
}

// waitCallers waits until game id has n callers (or is unloaded, for n == 0).
func waitCallers(t *testing.T, s *server, id string, n int) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		s.mu.Lock()
		g := s.games[id]
		s.mu.Unlock()
		if g == nil {
			if n == 0 {
				return
			}
			continue
		}
		g.mu.Lock()
		c := g.callers
		g.mu.Unlock()
		if c == n {
			return
		}
	}
	t.Fatalf("game %s never had %d callers", id, n)
}

// TestKeepAliveRecovered: the recovered callback runs once each time the
// keep-alive works again after failing, and never while it just works.
func TestKeepAliveRecovered(t *testing.T) {
	var n, fail atomic.Int32 // fail: how many of the next requests get a 503
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		if fail.Add(-1) >= 0 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()
	f := newSafetyFeed(ts.URL+"/liveSafety", "uu", "pp")
	f.client = &http.Client{Timeout: 5 * time.Second}
	f.keepAliveEvery = 10 * time.Millisecond

	var recovered atomic.Int32
	wait := func(reqs int32) {
		t.Helper()
		for deadline := time.Now().Add(2 * time.Second); n.Load() < reqs; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("only %d keep-alives", n.Load())
			}
		}
	}
	fail.Store(2) // the first 2 fail, then it works
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.keepAlive(ctx, 1, func() { recovered.Add(1) }); close(done) }()
	wait(6)
	if r := recovered.Load(); r != 1 {
		t.Fatalf("recovered %d times after one outage, want 1", r)
	}
	fail.Store(3) // a 2nd outage
	wait(n.Load() + 6)
	cancel()
	<-done
	if r := recovered.Load(); r != 2 {
		t.Fatalf("recovered %d times after two outages, want 2", r)
	}

	// Working from the start: never called.
	n.Store(0)
	fail.Store(0)
	recovered.Store(0)
	ctx, cancel = context.WithCancel(context.Background())
	done = make(chan struct{})
	go func() { f.keepAlive(ctx, 1, func() { recovered.Add(1) }); close(done) }()
	wait(4)
	cancel()
	<-done
	if r := recovered.Load(); r != 0 {
		t.Fatalf("recovered %d times without an outage", r)
	}
}
