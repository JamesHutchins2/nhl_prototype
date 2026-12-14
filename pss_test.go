package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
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
