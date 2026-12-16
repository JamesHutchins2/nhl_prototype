package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeUbiq stands in for all of Ubiq (schedule, liveSafety, keep-alive) and records every request it gets.
// The env points configureUbiq at it, with credentials set, so only UBIQ_LIVE_SAFETY_ENABLED decides what is sent.
type fakeUbiq struct {
	mu       sync.Mutex
	requests []string // "METHOD /path"
}

func (f *fakeUbiq) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.requests...)
}

func startFakeUbiq(t *testing.T) (*fakeUbiq, *httptest.Server) {
	f := &fakeUbiq{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.requests = append(f.requests, r.Method+" "+r.URL.Path)
		f.mu.Unlock()
		io.Copy(io.Discard, r.Body)
		if r.Method == "GET" && r.URL.Path == "/event/" {
			json.NewEncoder(w).Encode([]map[string]any{})
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(ts.Close)
	t.Setenv("UBIQ_API_USERNAME", "uu")
	t.Setenv("UBIQ_API_PASSWORD", "pp")
	t.Setenv("LIVE_SAFETY_URL", ts.URL+"/liveSafety")
	t.Setenv("KEEPALIVE_INTERVAL", "1s")
	t.Cleanup(func() { liveSafety = nil })
	return f, ts
}

// useCallerApp exercises what callers and traders do: schedule page, a caller's taps that set safety on a Ubiq
// event id, a trader watching, then everyone leaving. It returns the schedule's status code.
func useCallerApp(t *testing.T, ts *httptest.Server, s *server) int {
	t.Helper()
	scheduleStatus := get(t, ts, "/caller/schedule", "caller", "cpass", nil).StatusCode
	const query = "?game=12345&home=ATL&away=BOS"
	caller := dial(t, ts, "/caller/ws"+query, "caller", "cpass")
	caller.expect("history")
	trader := dial(t, ts, "/trader/ws"+query, "trader", "tpass")
	trader.expect("history")
	caller.send(stateEvent(1, "danger", "", "danger", "P1"))
	caller.expect("ack")
	caller.send(stateEvent(2, "goal", `"team":"home"`, "danger", "P1"))
	caller.expect("ack")
	caller.send(stateEvent(3, "safe", "", "safe", "P1"))
	caller.expect("ack")
	time.Sleep(300 * time.Millisecond) // let any background sends happen
	caller.ws.CloseNow()
	trader.ws.CloseNow()
	waitUnloaded(t, s)
	return scheduleStatus
}

// TestLiveSafetySwitchOff: with UBIQ_LIVE_SAFETY_ENABLED unset, empty, false or 0, Ubiq gets the schedule read and
// nothing else (no safety POSTs, no keep-alives), even with credentials set; taps are still acked and logged.
func TestLiveSafetySwitchOff(t *testing.T) {
	for _, value := range []string{"unset", "", "false", "0"} {
		t.Run(value, func(t *testing.T) {
			ubiq, ubiqServer := startFakeUbiq(t)
			t.Setenv("UBIQ_LIVE_SAFETY_ENABLED", value)
			if value == "unset" {
				os.Unsetenv("UBIQ_LIVE_SAFETY_ENABLED") // t.Setenv restores it afterwards
			}
			ts, dataDir, s := startServer(t)
			s.ubiq.url = ubiqServer.URL + "/event/"
			configureUbiq(s)
			if liveSafety != nil || s.ubiq.user != "uu" {
				t.Fatalf("liveSafety=%v ubiq.user=%q, want no feed and the schedule configured", liveSafety, s.ubiq.user)
			}
			if status := useCallerApp(t, ts, s); status != http.StatusOK {
				t.Fatalf("schedule: %d, want 200", status)
			}
			if lines := readLogLines(t, dataDir, "12345"); len(lines) != 4 { // game line + 3 events
				t.Fatalf("log has %d lines, want 4", len(lines))
			}
			time.Sleep(200 * time.Millisecond) // a keep-alive would have gone at once and a safety post within this
			if seen := ubiq.seen(); len(seen) != 1 || seen[0] != "GET /event/" {
				t.Fatalf("Ubiq got %v, want only the schedule GET", seen)
			}
		})
	}
}

// TestLiveSafetySwitchOn: with UBIQ_LIVE_SAFETY_ENABLED=true the existing behaviour holds: schedule read, keep-alive
// and live safety posts all go to Ubiq.
func TestLiveSafetySwitchOn(t *testing.T) {
	ubiq, ubiqServer := startFakeUbiq(t)
	t.Setenv("UBIQ_LIVE_SAFETY_ENABLED", "true")
	ts, _, s := startServer(t)
	s.ubiq.url = ubiqServer.URL + "/event/"
	configureUbiq(s)
	if liveSafety == nil || s.ubiq.user != "uu" || liveSafety.keepAliveEvery != time.Second {
		t.Fatalf("switched on but not configured: liveSafety=%v ubiq.user=%q", liveSafety, s.ubiq.user)
	}
	if status := useCallerApp(t, ts, s); status != http.StatusOK {
		t.Fatalf("schedule: %d, want 200", status)
	}
	counts := map[string]int{}
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		counts = map[string]int{}
		for _, request := range ubiq.seen() {
			counts[request]++
		}
		// danger, goal (danger again) and safe; nothing on connect, as the game had no safety state yet.
		if counts["POST /liveSafety"] >= 3 {
			break
		}
	}
	if counts["GET /event/"] != 1 || counts["POST /liveSafety"] != 3 || counts["POST /liveSafety/keepAliveEvent"] < 1 {
		t.Fatalf("Ubiq got %v", counts)
	}
}

func TestEnvBool(t *testing.T) {
	for value, want := range map[string]bool{"": false, "false": false, "0": false, "true": true, "1": true, "TRUE": true} {
		t.Setenv("UBIQ_LIVE_SAFETY_ENABLED", value)
		if got, err := envBool("UBIQ_LIVE_SAFETY_ENABLED"); err != nil || got != want {
			t.Errorf("UBIQ_LIVE_SAFETY_ENABLED=%q: %t, %v; want %t", value, got, err, want)
		}
	}
	t.Setenv("UBIQ_LIVE_SAFETY_ENABLED", "yes please")
	if got, err := envBool("UBIQ_LIVE_SAFETY_ENABLED"); err == nil || got || !strings.Contains(err.Error(), "UBIQ_LIVE_SAFETY_ENABLED") {
		t.Errorf("bad value: %t, %v", got, err)
	}
}
