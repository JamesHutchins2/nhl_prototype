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

// fakeLiveSafety stands in for Ubiq's liveSafety endpoint: it checks each request and passes its body on.
// failFirst = how many first requests get a 503.
func fakeLiveSafety(t *testing.T, failFirst int32) (<-chan safetyMessage, *safetyFeed) {
	received := make(chan safetyMessage, 100)
	var requests atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, password, ok := r.BasicAuth(); !ok || user != "uu" || password != "pp" || r.Method != "POST" ||
			r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("bad request: %s auth=%v", r.Method, ok)
		}
		if requests.Add(1) <= failFirst {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		b, _ := io.ReadAll(r.Body)
		var message safetyMessage
		if err := json.Unmarshal(b, &message); err != nil {
			t.Errorf("bad body %s: %v", b, err)
		}
		received <- message
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(ts.Close)
	feed := newSafetyFeed(ts.URL, "uu", "pp")
	feed.http = &http.Client{Timeout: 5 * time.Second} // this fake takes Basic auth; NTLM is TestSafetyNTLM's job
	feed.retryWait = time.Millisecond
	liveSafety = feed
	t.Cleanup(func() { liveSafety = nil })
	return received, feed
}

// expectSafe reads the next messages and checks their `safe` values, then that nothing more comes.
func expectSafe(t *testing.T, received <-chan safetyMessage, eventID int64, want ...bool) {
	t.Helper()
	for i, safe := range want {
		select {
		case message := <-received:
			if message.EventID != eventID || message.Safe != safe || message.SentBy != safetySentBy {
				t.Fatalf("message %d = %+v, want eventId %d safe %t", i, message, eventID, safe)
			}
			if _, err := time.Parse(time.RFC3339Nano, message.SentAt); err != nil || !strings.HasSuffix(message.SentAt, "Z") {
				t.Fatalf("sentAt %q", message.SentAt)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("message %d (safe %t) never came", i, safe)
		}
	}
	select {
	case message := <-received:
		t.Fatalf("unexpected message %+v", message)
	case <-time.After(100 * time.Millisecond):
	}
}

// parsedEvent builds an event with the given safety and period in its state, as parseEvent would return it.
func parsedEvent(t *testing.T, seq int64, eventType, extra, safety, period string) Event {
	t.Helper()
	parsed, err := parseEvent([]byte(stateEvent(seq, eventType, extra, safety, period)))
	if err != nil {
		t.Fatalf("bad test event: %v", err)
	}
	return parsed
}

func TestLiveSafety(t *testing.T) {
	received, _ := fakeLiveSafety(t, 0)
	dataDir := t.TempDir()
	g, err := loadGame(dataDir, "12345", "ATL", "BOS")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range []Event{
		parsedEvent(t, 1, "sides_confirmed", `"leftTeam":"away"`, "", "P1"),               // no safety state yet: nothing
		parsedEvent(t, 2, "danger", "", "danger", "P1"),                                   // DANGER
		parsedEvent(t, 3, "goal", `"team":"home"`, "danger", "P1"),                        // a goal in regulation sets DANGER again: sent though unchanged
		parsedEvent(t, 4, "safe", "", "safe", "P1"),                                       // SAFE
		parsedEvent(t, 5, "safe", "", "safe", "P1"),                                       // SAFE again: sent
		parsedEvent(t, 6, "puck_live", "", "safe", "P1"),                                  // does not touch safety: nothing
		parsedEvent(t, 7, "undo", `"undoes":6`, "safe", "P1"),                             // undo, state unchanged: nothing
		parsedEvent(t, 8, "undo", `"undoes":5`, "safe", "P1"),                             // undo, state unchanged: nothing
		parsedEvent(t, 9, "undo", `"undoes":4`, "danger", "P1"),                           // undo of SAFE: back to DANGER, sent
		parsedEvent(t, 10, "period_changed", `"period":"OT"`, "danger", "OT"),             // period change: nothing
		parsedEvent(t, 11, "goal", `"team":"away"`, "danger", "OT"),                       // a goal in OT does not set safety: nothing
		parsedEvent(t, 12, "penalty_called", `"team":"away","ref":"p12"`, "danger", "OT"), // nor does a penalty in OT
	} {
		if err := g.addEvent(e); err != nil {
			t.Fatal(err)
		}
	}
	g.addEvent(parsedEvent(t, 2, "safe", "", "safe", "P1")) // a duplicate seq: not logged, not sent
	expectSafe(t, received, 12345, false, false, true, true, false)
	g.logFile.Close()

	// A reloaded log keeps the state: an undo that does not change it sends nothing.
	g, err = loadGame(dataDir, "12345", "ATL", "BOS")
	if err != nil {
		t.Fatal(err)
	}
	defer g.logFile.Close()
	if g.safety != "danger" {
		t.Fatalf("safety after reload = %q", g.safety)
	}
	g.addEvent(parsedEvent(t, 13, "undo", `"undoes":12`, "danger", "OT"))
	g.addEvent(parsedEvent(t, 14, "period_changed", `"period":"P3"`, "danger", "P3"))
	g.addEvent(parsedEvent(t, 15, "penalty_called", `"team":"home","ref":"p15"`, "danger", "P3"))
	expectSafe(t, received, 12345, false)
}

func TestLiveSafetyDemoGame(t *testing.T) {
	received, _ := fakeLiveSafety(t, 0)
	g, err := loadGame(t.TempDir(), "test", "HOM", "AWY")
	if err != nil {
		t.Fatal(err)
	}
	defer g.logFile.Close()
	g.addEvent(parsedEvent(t, 1, "danger", "", "danger", "P1"))
	expectSafe(t, received, 0) // not a Ubiq event id: nothing sent
}

func TestLiveSafetyRetriesInOrder(t *testing.T) {
	received, feed := fakeLiveSafety(t, 2) // the first 2 requests fail, the 3rd attempt gets through
	feed.send(7, false)
	feed.send(7, true)
	feed.send(7, false)
	expectSafe(t, received, 7, false, true, false)
	feed.mu.Lock()
	defer feed.mu.Unlock()
	if len(feed.waiting) != 0 {
		t.Fatalf("messages left waiting: %v", feed.waiting)
	}
}

func TestLiveSafetyGivesUp(t *testing.T) {
	received, feed := fakeLiveSafety(t, safetyAttempts) // every attempt of the 1st message fails
	feed.send(7, false)
	feed.send(7, true)
	expectSafe(t, received, 7, true)
}

// TestSafetyNTLM: the real client answers an NTLM challenge with an NTLM negotiate message and never sends the
// credentials as Basic auth.
func TestSafetyNTLM(t *testing.T) {
	var negotiated atomic.Bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization := r.Header.Get("Authorization")
		switch {
		case strings.HasPrefix(authorization, "Basic "):
			t.Errorf("credentials sent as Basic auth")
		case strings.HasPrefix(authorization, "NTLM "):
			message, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(authorization, "NTLM "))
			if err != nil || len(message) < 12 || string(message[:8]) != "NTLMSSP\x00" || message[8] != 1 {
				t.Errorf("not an NTLM negotiate message: %q", authorization)
			}
			negotiated.Store(true)
			w.WriteHeader(http.StatusForbidden) // end the handshake here
			return
		}
		w.Header().Set("WWW-Authenticate", "NTLM")
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer ts.Close()
	feed := newSafetyFeed(ts.URL, "uu", "pp")
	if _, err := feed.postSafety(1, true); err == nil || !negotiated.Load() {
		t.Fatalf("err = %v, negotiated = %t", err, negotiated.Load())
	}
}

// TestSafetyHTTP1: NTLM must run over HTTP/1.1, so the client offers only http/1.1 and gets HTTP/1.1 even from a
// server that prefers HTTP/2.
func TestSafetyHTTP1(t *testing.T) {
	var protocol atomic.Value
	ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		protocol.Store(r.Proto)
		w.WriteHeader(http.StatusNoContent)
	}))
	ts.EnableHTTP2 = true
	ts.StartTLS()
	defer ts.Close()
	client := ntlmClient(5 * time.Second)
	transport := client.Transport.(ntlmssp.Negotiator).RoundTripper.(*http.Transport)
	transport.TLSClientConfig.RootCAs = ts.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	res, err := client.Post(ts.URL, "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if p, _ := protocol.Load().(string); p != "HTTP/1.1" {
		t.Fatalf("protocol = %q, want HTTP/1.1", p)
	}
}

// fakeKeepAlive stands in for Ubiq's /liveSafety/keepAliveEvent and passes each message on; the feed sends to it
// every 30ms.
func fakeKeepAlive(t *testing.T) <-chan keepAliveMessage {
	received := make(chan keepAliveMessage, 1000)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/liveSafety/keepAliveEvent" || r.Method != "POST" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		var message keepAliveMessage
		b, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(b, &message); err != nil || message.SentBy != safetySentBy || !strings.HasSuffix(message.SentAt, "Z") {
			t.Errorf("bad keep-alive %s", b)
		}
		received <- message
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(ts.Close)
	feed := newSafetyFeed(ts.URL+"/liveSafety", "uu", "pp")
	feed.http = &http.Client{Timeout: 5 * time.Second}
	feed.keepAliveEvery = 30 * time.Millisecond
	liveSafety = feed
	t.Cleanup(func() { liveSafety = nil })
	return received
}

// countKeepAlives drains received for d and returns how many messages came, all for eventID.
func countKeepAlives(t *testing.T, received <-chan keepAliveMessage, eventID int64, d time.Duration) int {
	t.Helper()
	count, end := 0, time.After(d)
	for {
		select {
		case message := <-received:
			if message.EventID != eventID {
				t.Fatalf("keep-alive for %d, want %d", message.EventID, eventID)
			}
			count++
		case <-end:
			return count
		}
	}
}

func TestKeepAlive(t *testing.T) {
	received := fakeKeepAlive(t)
	ts, _, s := startServer(t)

	// A trader alone, or a caller on the demo game: no keep-alive.
	trader := dial(t, ts, "/trader/ws?game=12345&home=ATL&away=BOS", "trader", "tpass")
	demo := dial(t, ts, "/caller/ws?game=test&home=HOM&away=AWY", "caller", "cpass")
	if n := countKeepAlives(t, received, 12345, 150*time.Millisecond); n != 0 {
		t.Fatalf("%d keep-alives without a caller", n)
	}
	demo.ws.CloseNow()

	// A caller connects: one at once, then every 30ms.
	caller := dial(t, ts, "/caller/ws?game=12345&home=ATL&away=BOS", "caller", "cpass")
	if n := countKeepAlives(t, received, 12345, 200*time.Millisecond); n < 3 {
		t.Fatalf("%d keep-alives in 200ms with a caller, want several", n)
	}

	// The caller leaves (the trader stays): they stop.
	caller.ws.CloseNow()
	time.Sleep(100 * time.Millisecond)
	countKeepAlives(t, received, 12345, 0) // drain the ones sent while it was closing
	if n := countKeepAlives(t, received, 12345, 150*time.Millisecond); n != 0 {
		t.Fatalf("%d keep-alives after the caller left", n)
	}
	s.mu.Lock()
	g := s.games["12345"]
	s.mu.Unlock()
	if g == nil {
		t.Fatal("game closed while the trader is connected")
	}
	g.mu.Lock()
	stillRunning := g.stopKeepAlive != nil
	g.mu.Unlock()
	if stillRunning {
		t.Fatal("keep-alive sender still set")
	}
	trader.ws.CloseNow()
}

// TestCallerPingTiming: with a keep-alive shorter than the usual ping, a caller's WebSocket is pinged at the
// keep-alive rate (at least 1s apart).
func TestCallerPingTiming(t *testing.T) {
	if every, timeout := callerPingTiming(); every != pingInterval || timeout != pingInterval {
		t.Fatalf("no feed: %v, %v", every, timeout)
	}
	liveSafety = &safetyFeed{keepAliveEvery: 3 * time.Second}
	defer func() { liveSafety = nil }()
	if every, timeout := callerPingTiming(); every != 3*time.Second || timeout != 5*time.Second {
		t.Fatalf("3s keep-alive: %v, %v", every, timeout)
	}
	liveSafety.keepAliveEvery = 100 * time.Millisecond
	if every, _ := callerPingTiming(); every != time.Second {
		t.Fatalf("100ms keep-alive: ping every %v, want 1s", every)
	}
}

// TestLiveSafetyOnConnect: when a game's caller count goes 0 -> 1 (a caller connects, or reconnects after a drop or
// a server restart), the safety state in force is sent again, since Ubiq may have moved on while it heard nothing.
// A 2nd caller, a trader, no state yet or the demo game send nothing.
func TestLiveSafetyOnConnect(t *testing.T) {
	received, _ := fakeLiveSafety(t, 0)
	ts, _, s := startServer(t)
	const path = "/caller/ws?game=12345&home=ATL&away=BOS"

	caller := dial(t, ts, path, "caller", "cpass") // empty log, no state yet: nothing
	caller.expect("history")
	expectSafe(t, received, 12345)
	caller.send(stateEvent(1, "danger", "", "danger", "P1"))
	caller.expect("ack")
	caller.send(stateEvent(2, "safe", "", "safe", "P1"))
	caller.expect("ack")
	expectSafe(t, received, 12345, false, true)

	// A 2nd caller and a trader while the caller is connected: nothing.
	secondCaller := dial(t, ts, path, "caller", "cpass")
	secondCaller.expect("history")
	trader := dial(t, ts, "/trader/ws?game=12345&home=ATL&away=BOS", "trader", "tpass")
	trader.expect("history")
	expectSafe(t, received, 12345)

	// Both callers drop (the trader keeps the game loaded), one reconnects: SAFE again.
	caller.ws.CloseNow()
	secondCaller.ws.CloseNow()
	waitCallers(t, s, "12345", 0)
	caller = dial(t, ts, path, "caller", "cpass")
	caller.expect("history")
	expectSafe(t, received, 12345, true)

	// Everyone leaves (the game is closed, as after a restart), the caller comes back: read from the log, sent.
	caller.ws.CloseNow()
	trader.ws.CloseNow()
	waitUnloaded(t, s)
	caller = dial(t, ts, path, "caller", "cpass")
	caller.expect("history")
	expectSafe(t, received, 12345, true)

	// The demo game is not a Ubiq event.
	demo := dial(t, ts, "/caller/ws?game=test&home=HOM&away=AWY", "caller", "cpass")
	demo.expect("history")
	demo.send(stateEvent(1, "danger", "", "danger", "P1"))
	demo.expect("ack")
	demo.ws.CloseNow()
	waitCallers(t, s, "test", 0)
	demo = dial(t, ts, "/caller/ws?game=test&home=HOM&away=AWY", "caller", "cpass")
	demo.expect("history")
	expectSafe(t, received, 12345)
}

// waitCallers waits until game id has n callers (or is closed, for n == 0).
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
		callers := len(g.callers)
		g.mu.Unlock()
		if callers == n {
			return
		}
	}
	t.Fatalf("game %s never had %d callers", id, n)
}

// TestKeepAliveRecovered: the recovered callback runs once each time the keep-alive works again after failing, and
// never while it just works.
func TestKeepAliveRecovered(t *testing.T) {
	var requests, failNext atomic.Int32 // failNext: how many of the next requests get a 503
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if failNext.Add(-1) >= 0 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()
	feed := newSafetyFeed(ts.URL+"/liveSafety", "uu", "pp")
	feed.http = &http.Client{Timeout: 5 * time.Second}
	feed.keepAliveEvery = 10 * time.Millisecond

	var recovered atomic.Int32
	waitForRequests := func(n int32) {
		t.Helper()
		for deadline := time.Now().Add(2 * time.Second); requests.Load() < n; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("only %d keep-alives", requests.Load())
			}
		}
	}
	failNext.Store(2) // the first 2 fail, then it works
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { feed.keepAlive(ctx, 1, func() { recovered.Add(1) }); close(done) }()
	waitForRequests(6)
	if r := recovered.Load(); r != 1 {
		t.Fatalf("recovered %d times after one outage, want 1", r)
	}
	failNext.Store(3) // a 2nd outage
	waitForRequests(requests.Load() + 6)
	cancel()
	<-done
	if r := recovered.Load(); r != 2 {
		t.Fatalf("recovered %d times after two outages, want 2", r)
	}

	// Working from the start: never called.
	requests.Store(0)
	failNext.Store(0)
	recovered.Store(0)
	ctx, cancel = context.WithCancel(context.Background())
	done = make(chan struct{})
	go func() { feed.keepAlive(ctx, 1, func() { recovered.Add(1) }); close(done) }()
	waitForRequests(4)
	cancel()
	<-done
	if r := recovered.Load(); r != 0 {
		t.Fatalf("recovered %d times without an outage", r)
	}
}

func TestSetsSafety(t *testing.T) {
	for _, c := range []struct {
		eventType, period string
		want              bool
	}{
		{"danger", "P1", true}, {"safe", "OT", true}, {"goal", "P3", true}, {"goal", "OT", false},
		{"penalty_called", "P2", true}, {"penalty_called", "OT", false},
		{"delayed_penalty_ended", "P1", false}, {"penalty_outcome", "P1", false},
		{"puck_live", "P1", false}, {"undo", "P1", false},
	} {
		if got := setsSafety(c.eventType, c.period); got != c.want {
			t.Errorf("setsSafety(%s, %s) = %t", c.eventType, c.period, got)
		}
	}
}

// An event with safetySet (rules.js worked out that it set level 1) is sent even when the state did not change:
// a scored penalty shot, a lost coach's challenge (its automatic penalty), a goal awarded by a review.
func TestLiveSafetySafetySetFlag(t *testing.T) {
	received, _ := fakeLiveSafety(t, 0)
	g, err := loadGame(t.TempDir(), "12345", "ATL", "BOS")
	if err != nil {
		t.Fatal(err)
	}
	defer g.logFile.Close()
	for _, e := range []Event{
		parsedEvent(t, 1, "danger", "", "danger", "P1"),                                                                     // DANGER
		parsedEvent(t, 2, "penalty_shot_awarded", `"team":"home","ref":"s2"`, "danger", "P1"),                               // nothing
		parsedEvent(t, 3, "penalty_shot_result", `"ref":"s2","scored":true,"safetySet":true`, "danger", "P1"),               // a goal: DANGER again
		parsedEvent(t, 4, "review_opened", `"ref":"r4","team":"away","targetKind":"goal","targetRef":"g3"`, "danger", "P1"), // nothing
		parsedEvent(t, 5, "review_result", `"ref":"r4","result":"stands","safetySet":true`, "danger", "P1"),                 // lost: a penalty, DANGER again
		parsedEvent(t, 6, "review_opened", `"ref":"r6","team":"away","targetKind":"goal","targetRef":"g3"`, "danger", "P1"),
		parsedEvent(t, 7, "review_result", `"ref":"r6","result":"overturned"`, "danger", "P1"), // goal off: nothing
	} {
		if err := g.addEvent(e); err != nil {
			t.Fatal(err)
		}
	}
	expectSafe(t, received, 12345, false, false, false)
}
