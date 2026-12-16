package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The price selection service's bridge: off without PSS_PASS; with it, its own login reads the logs (by byte range,
// to tail them) and posts prompts recorded as from "pss". The other logins cannot use it, nor it theirs.
func TestPssBridge(t *testing.T) {
	ts, _, _ := startServer(t)
	if resp := get(t, ts, "/pss/logs/", "trader", "tpass", nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("bridge without PSS_PASS: %d", resp.StatusCode)
	}

	dataDir := t.TempDir()
	s := newServer(dataDir, newAccount("caller", "caller", "cpass"), newAccount("trader", "trader", "tpass"))
	pss := newAccount("pss", "pss", "ppass")
	s.pss = &pss
	ts = httptest.NewServer(s.routes())
	t.Cleanup(ts.Close)

	caller := dial(t, ts, "/caller/ws"+gameQuery, "caller", "cpass")
	caller.historyInbound()
	caller.send(goal(1))
	caller.expect("ack")

	for _, who := range [][2]string{{"trader", "tpass"}, {"caller", "cpass"}} {
		if resp := get(t, ts, "/pss/logs/", who[0], who[1], nil); resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("/pss/logs/ as %s: %d", who[0], resp.StatusCode)
		}
	}
	if resp := get(t, ts, "/trader/logs/", "pss", "ppass", nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("/trader/logs/ as pss: %d", resp.StatusCode)
	}
	resp := get(t, ts, "/pss/logs/", "pss", "ppass", nil)
	if body, _ := io.ReadAll(resp.Body); resp.StatusCode != 200 || strings.TrimSpace(string(body)) != `["g1"]` {
		t.Fatalf("/pss/logs/: %d %s", resp.StatusCode, body)
	}

	// Tailing: the whole log, then only what comes after a byte offset.
	resp = get(t, ts, "/pss/logs/g1.jsonl", "pss", "ppass", nil)
	whole, _ := io.ReadAll(resp.Body)
	lines := strings.Split(strings.TrimSpace(string(whole)), "\n")
	if resp.StatusCode != 200 || len(lines) != 2 || !strings.Contains(lines[0], `"home":"ATL"`) {
		t.Fatalf("log: %d %q", resp.StatusCode, whole)
	}
	request, _ := http.NewRequest("GET", ts.URL+"/pss/logs/g1.jsonl", nil)
	request.SetBasicAuth("pss", "ppass")
	request.Header.Set("Range", "bytes="+strconv.Itoa(len(lines[0])+1)+"-")
	resp, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	tail, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusPartialContent || strings.TrimSpace(string(tail)) != lines[1] {
		t.Fatalf("range: %d %q", resp.StatusCode, tail)
	}

	status, body := postJSON(t, ts, ts.URL+"/pss/prompt"+gameQuery,
		`{"type":"prompt","id":"pss-g1-1","prompt":{"about":{"kind":"goal","seq":1},"field":"goal_team","theirs":"away","mine":"home"}}`,
		"pss", "ppass")
	if status != 200 || !strings.Contains(body, `"from":"pss"`) || !strings.Contains(body, `"id":"pss-g1-1"`) {
		t.Fatalf("pss prompt: %d %s", status, body)
	}
	if got := caller.expectInbound(); got.ID != "pss-g1-1" || got.From != "pss" {
		t.Fatalf("caller got %+v", got)
	}
	if status, _ := postJSON(t, ts, ts.URL+"/pss/prompt"+gameQuery, `{"type":"prompt_withdrawn","promptRef":"pss-g1-1"}`,
		"trader", "tpass"); status != http.StatusUnauthorized {
		t.Fatalf("pss prompt as trader: %d", status)
	}
}

// The price selection service follows a game on /pss/ws: only a game whose log exists (it never creates one), the
// history names the teams and resumes after afterSeq, then every event and inbound message arrives as it happens.
func TestPssWebSocket(t *testing.T) {
	dataDir := t.TempDir()
	s := newServer(dataDir, newAccount("caller", "caller", "cpass"), newAccount("trader", "trader", "tpass"))
	pss := newAccount("pss", "pss", "ppass")
	s.pss = &pss
	ts := httptest.NewServer(s.routes())
	t.Cleanup(ts.Close)

	if resp := get(t, ts, "/pss/ws?game=g1", "pss", "ppass", nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("no log yet: %d", resp.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "g1.jsonl")); !os.IsNotExist(err) {
		t.Fatalf("/pss/ws created a log: %v", err)
	}
	if resp := get(t, ts, "/pss/ws?game=bad%20id", "pss", "ppass", nil); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad game: %d", resp.StatusCode)
	}
	for _, who := range [][2]string{{"trader", "tpass"}, {"caller", "cpass"}} {
		if resp := get(t, ts, "/pss/ws?game=g1", who[0], who[1], nil); resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("/pss/ws as %s: %d", who[0], resp.StatusCode)
		}
	}

	caller := dial(t, ts, "/caller/ws"+gameQuery, "caller", "cpass")
	caller.historyInbound()
	caller.send(goal(1))
	caller.expect("ack")

	follower := dial(t, ts, "/pss/ws?game=g1", "pss", "ppass")
	var history struct {
		serverMessage
		Game gameInfo `json:"game"`
	}
	if err := json.Unmarshal(follower.read(2*time.Second), &history); err != nil || history.Type != "history" ||
		history.Game != (gameInfo{ID: "g1", Home: "ATL", Away: "BOS"}) || len(history.Events) != 1 {
		t.Fatalf("history: %+v %v", history, err)
	}

	caller.send(goal(2))
	caller.expect("ack")
	if got := follower.expect("event"); parseLogLine(t, got.Event).Seq != 2 {
		t.Fatalf("event: %+v", got)
	}
	status, _ := postJSON(t, ts, ts.URL+"/pss/prompt"+gameQuery,
		`{"type":"prompt","id":"pss-g1-1","prompt":{"about":{"kind":"goal","seq":1},"field":"goal_team","theirs":"away"}}`,
		"pss", "ppass")
	if got := follower.expectInbound(); status != 200 || got.ID != "pss-g1-1" || got.From != "pss" {
		t.Fatalf("inbound: %d %+v", status, got)
	}

	resumed := dial(t, ts, "/pss/ws?game=g1&afterSeq=1", "pss", "ppass")
	inbound, _, resumedHistory := resumed.historyInbound()
	if resumedHistory.ResumedAfterSeq != 1 || len(resumedHistory.Events) != 1 || len(inbound) != 1 ||
		parseLogLine(t, resumedHistory.Events[0]).Seq != 2 {
		t.Fatalf("resumed history: %+v, %d inbound", resumedHistory, len(inbound))
	}

	// After the game is closed (nobody connected) it loads again from its log, teams included.
	caller.ws.Close(1000, "")
	follower.ws.Close(1000, "")
	resumed.ws.Close(1000, "")
	waitUnloaded(t, s)
	again := dial(t, ts, "/pss/ws?game=g1", "pss", "ppass")
	history.Game = gameInfo{}
	if err := json.Unmarshal(again.read(2*time.Second), &history); err != nil ||
		history.Game != (gameInfo{ID: "g1", Home: "ATL", Away: "BOS"}) || len(history.Events) != 2 {
		t.Fatalf("history after reload: %+v %v", history, err)
	}
}
