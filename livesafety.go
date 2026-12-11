// Live safety feed: every time the central danger state is set, even to the
// value it already had, the server POSTs it to Ubiq's liveSafety endpoint
// (NTLM with the UBIQ_API_* credentials: Ubiq refuses Basic auth there with a
// 403). See ARCHITECTURE.md.
//
// Keep-alive: while a caller is connected to a game (its WebSocket open and
// answering pings), the server also POSTs {eventId, sentBy, sentAt} to
// <LIVE_SAFETY_URL>/keepAliveEvent every KEEPALIVE_INTERVAL.
//
// Sends are in the background, in order per game, with a few retries, so they
// never delay the log write or the caller's ack.
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Azure/go-ntlmssp"
)

const (
	defaultLiveSafetyURL = "https://api.ubiqanalytics.com/liveSafety"
	safetySentBy         = "quant"
	safetyAttempts       = 3    // per message, then it is dropped (logged)
	safetyMaxQueue       = 1000 // pending messages per game

	keepAlivePath         = "/keepAliveEvent" // appended to LIVE_SAFETY_URL
	defaultKeepAliveEvery = 5 * time.Second   // KEEPALIVE_INTERVAL
)

// safety is the feed, nil when off (no Ubiq credentials). Set in main.
var safety *safetyFeed

type safetyMsg struct {
	EventID int64  `json:"eventId"`
	Safe    bool   `json:"safe"`
	SentBy  string `json:"sentBy"`
	SentAt  string `json:"sentAt"`
}

type keepAliveMsg struct {
	EventID int64  `json:"eventId"`
	SentBy  string `json:"sentBy"`
	SentAt  string `json:"sentAt"`
}

type safetyFeed struct {
	url, user, pass string
	client          *http.Client
	retryWait       time.Duration // times the attempt number

	keepAliveURL   string
	keepAliveEvery time.Duration // 0 = no keep-alive

	mu     sync.Mutex
	queues map[int64][]bool // per Ubiq event id: pending `safe` values, oldest first. An entry = its sender runs
}

func newSafetyFeed(url, user, pass string) *safetyFeed {
	return &safetyFeed{url: url, user: user, pass: pass, client: ntlmClient(5 * time.Second),
		retryWait: time.Second, queues: map[int64][]bool{},
		keepAliveURL: strings.TrimSuffix(url, "/") + keepAlivePath}
}

// ntlmClient: an HTTP client that answers a server's NTLM / Negotiate challenge
// with the credentials set by SetBasicAuth on each request. It sends the
// request without credentials first and never falls back to sending Basic auth.
//
// HTTP/1.1 only: NTLM authenticates a connection, and IIS does not support it
// over HTTP/2 (Ubiq answered every handshake over HTTP/2 with 401). So the TLS
// handshake offers only http/1.1 and HTTP/2 is switched off.
func ntlmClient(timeout time.Duration) *http.Client {
	tr := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		TLSClientConfig:     &tls.Config{NextProtos: []string{"http/1.1"}},
		TLSNextProto:        map[string]func(string, *tls.Conn) http.RoundTripper{}, // non-nil: no HTTP/2
		TLSHandshakeTimeout: 10 * time.Second,
		IdleConnTimeout:     90 * time.Second,
	}
	return &http.Client{Timeout: timeout, Transport: ntlmssp.Negotiator{RoundTripper: tr}}
}

// send queues a message without blocking; one goroutine per game sends them in order.
func (f *safetyFeed) send(id int64, safe bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	q, running := f.queues[id]
	if len(q) >= safetyMaxQueue {
		log.Printf("liveSafety %d: queue full, dropped safe=%t", id, safe)
		return
	}
	f.queues[id] = append(q, safe)
	if !running {
		go f.run(id)
	}
}

func (f *safetyFeed) run(id int64) {
	for {
		f.mu.Lock()
		q := f.queues[id]
		if len(q) == 0 {
			delete(f.queues, id)
			f.mu.Unlock()
			return
		}
		f.mu.Unlock()
		f.deliver(id, q[0])
		f.mu.Lock()
		f.queues[id] = f.queues[id][1:]
		f.mu.Unlock()
	}
}

func (f *safetyFeed) deliver(id int64, safe bool) {
	for try := 1; ; try++ {
		retry, err := f.post(id, safe)
		if err == nil {
			return
		}
		if !retry || try == safetyAttempts {
			log.Printf("liveSafety %d safe=%t: %v (attempt %d, giving up)", id, safe, err, try)
			return
		}
		log.Printf("liveSafety %d safe=%t: %v (attempt %d, retrying)", id, safe, err, try)
		time.Sleep(time.Duration(try) * f.retryWait)
	}
}

// post sends one message; retry reports whether a failure is worth retrying
// (network error, 5xx, 429).
func (f *safetyFeed) post(id int64, safe bool) (retry bool, err error) {
	return f.postJSON(context.Background(), f.url, safetyMsg{EventID: id, Safe: safe, SentBy: safetySentBy, SentAt: sentAt()})
}

func sentAt() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000Z") }

func (f *safetyFeed) postJSON(ctx context.Context, url string, v any) (retry bool, err error) {
	body, _ := json.Marshal(v)
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(f.user, f.pass) // only carries the credentials: the client turns them into NTLM
	res, err := f.client.Do(req)
	if err != nil {
		return true, err
	}
	io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
	res.Body.Close()
	if res.StatusCode/100 == 2 {
		return false, nil
	}
	return res.StatusCode >= 500 || res.StatusCode == http.StatusTooManyRequests, fmt.Errorf("HTTP %d", res.StatusCode)
}

// keepAlive POSTs to keepAliveURL now and then every keepAliveEvery until ctx
// ends (the game's last caller left). It logs the start, the first success,
// each change between failing and working, and the stop. recovered (may be
// nil) is called when a send works after one or more failed.
func (f *safetyFeed) keepAlive(ctx context.Context, id int64, recovered func()) {
	log.Printf("keepAlive %d: caller connected, sending every %v", id, f.keepAliveEvery)
	var sent, failed int
	defer func() { log.Printf("keepAlive %d: caller gone, stopped (%d sent, %d failed)", id, sent, failed) }()
	t := time.NewTicker(f.keepAliveEvery)
	defer t.Stop()
	ok := false // the last send worked
	for {
		_, err := f.postJSON(ctx, f.keepAliveURL, keepAliveMsg{EventID: id, SentBy: safetySentBy, SentAt: sentAt()})
		if ctx.Err() != nil {
			return // stopped mid-send: not counted
		}
		sent++
		switch {
		case err == nil && !ok:
			log.Printf("keepAlive %d: ok", id)
			ok = true
			if failed > 0 && recovered != nil {
				recovered()
			}
		case err != nil && (ok || failed == 0):
			log.Printf("keepAlive %d: %v (failing; logged again when it works)", id, err)
			ok = false
		}
		if err != nil {
			failed++
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// startKeepAlive starts the game's keep-alive sender (its first caller
// connected); stopKeepAlive stops it (its last caller left). g.mu must be held.
func (g *game) startKeepAlive() {
	if safety == nil || safety.keepAliveEvery <= 0 || g.ka != nil {
		return
	}
	id, err := strconv.ParseInt(g.id, 10, 64)
	if err != nil {
		return // not a Ubiq event, e.g. the demo game "test"
	}
	ctx, cancel := context.WithCancel(context.Background())
	g.ka = cancel
	go safety.keepAlive(ctx, id, func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if ctx.Err() == nil { // the caller is still connected
			g.sendSafety()
		}
	})
}

func (g *game) stopKeepAlive() {
	if g.ka != nil {
		g.ka()
		g.ka = nil
	}
}

// callerPing: how often the server pings a caller's WebSocket (closing it if
// no pong comes in time), so a caller that has gone (phone locked, network
// lost) stops the keep-alive within about two keep-alive intervals.
func callerPing() (every, timeout time.Duration) {
	every = pingInterval
	if safety != nil && safety.keepAliveEvery > 0 && safety.keepAliveEvery < every {
		every = max(safety.keepAliveEvery, time.Second)
	}
	return every, max(every, 5*time.Second)
}

// dangerOf reads the danger state d ("", "D" or "S") and the period q from an
// event's z: the positional string "p,d,q,…", or an object in legacy lines.
func dangerOf(z json.RawMessage) (d string, q int) {
	var s string
	if json.Unmarshal(z, &s) == nil {
		f := strings.SplitN(s, ",", 4)
		if len(f) < 3 {
			return "", 0
		}
		q, _ = strconv.Atoi(f[2])
		return f[1], q
	}
	var o struct {
		D string `json:"d"`
		Q int    `json:"q"`
	}
	json.Unmarshal(z, &o)
	return o.D, o.Q
}

// setsDanger: the events that set the danger state (as in NBA.reduce): DANGER /
// SAFE, and in regulation a goal or a delayed penalty going on.
func setsDanger(e string, q int) bool {
	switch e {
	case "D1", "D0":
		return true
	case "GH", "GA", "DPH1", "DPA1":
		return q <= 3
	}
	return false
}

// safety records the danger state after a new event and sends it when the
// event sets it (even unchanged) or changes it (an UNDO). g.mu must be held,
// which keeps a game's messages in log order.
func (g *game) safety(e string, z json.RawMessage) {
	prev := g.d
	d, q := dangerOf(z)
	g.d = d
	if !(setsDanger(e, q) || d != prev) {
		return
	}
	g.sendSafety()
}

// sendSafety queues the game's current danger state, if it has one and the
// game is a Ubiq event. Besides the events above, it is re-sent when a caller
// connects (the game's caller count goes 0 -> 1) and when the keep-alive
// works again after failing: Ubiq heard nothing from us in between and may
// have moved on, and otherwise nothing would tell it the state until the next
// event that sets it. g.mu must be held (keeps the messages in log order).
func (g *game) sendSafety() {
	if safety == nil || (g.d != "D" && g.d != "S") {
		return
	}
	id, err := strconv.ParseInt(g.id, 10, 64)
	if err != nil {
		return // not a Ubiq event, e.g. the demo game "test"
	}
	safety.send(id, g.d == "S")
}
