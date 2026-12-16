// Live safety feed: whenever a game's safety state (state.safety) is set, even to the value it already had, the
// server POSTs it to Ubiq's liveSafety endpoint. NTLM with the UBIQ_API_* credentials: Ubiq refuses Basic auth there
// with a 403. See ARCHITECTURE.md, "Live safety feed".
//
// Keep-alive: while a caller is connected to a game (its WebSocket open and answering pings), the server also POSTs
// {eventId, sentBy, sentAt} to <LIVE_SAFETY_URL>/keepAliveEvent every KEEPALIVE_INTERVAL.
//
// Sends happen in the background, in order per game, with a few retries, so they never delay the log write or the
// caller's acknowledgement.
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
	safetyAttempts       = 3    // tries per message, then it is logged and dropped
	safetyMaxQueue       = 1000 // messages waiting per game

	keepAlivePath         = "/keepAliveEvent" // added to LIVE_SAFETY_URL
	defaultKeepAliveEvery = 5 * time.Second   // KEEPALIVE_INTERVAL
)

// liveSafety is the feed, nil when it is off (UBIQ_LIVE_SAFETY_ENABLED not true, or no Ubiq credentials). Set in main.
var liveSafety *safetyFeed

// safetyMessage and keepAliveMessage are Ubiq's formats: do not change them.
type safetyMessage struct {
	EventID int64  `json:"eventId"`
	Safe    bool   `json:"safe"`
	SentBy  string `json:"sentBy"`
	SentAt  string `json:"sentAt"`
}

type keepAliveMessage struct {
	EventID int64  `json:"eventId"`
	SentBy  string `json:"sentBy"`
	SentAt  string `json:"sentAt"`
}

type safetyFeed struct {
	url, user, password string
	http                *http.Client
	retryWait           time.Duration // wait before retry n is n times this

	keepAliveURL   string
	keepAliveEvery time.Duration // 0 = no keep-alive

	mu sync.Mutex
	// waiting holds, per Ubiq event id, the `safe` values still to send, oldest first.
	// A game has an entry exactly while its sender goroutine runs.
	waiting map[int64][]bool
}

func newSafetyFeed(url, user, password string) *safetyFeed {
	return &safetyFeed{url: url, user: user, password: password, http: ntlmClient(5 * time.Second),
		retryWait: time.Second, waiting: map[int64][]bool{},
		keepAliveURL: strings.TrimSuffix(url, "/") + keepAlivePath}
}

// ntlmClient is an HTTP client that answers a server's NTLM / Negotiate challenge with the credentials set by
// SetBasicAuth on each request. It sends the request without credentials first and never sends them as Basic auth.
//
// HTTP/1.1 only: NTLM authenticates a connection, and IIS does not support it over HTTP/2 (Ubiq answered every
// handshake over HTTP/2 with 401). So the TLS handshake offers only http/1.1 and HTTP/2 is switched off.
func ntlmClient(timeout time.Duration) *http.Client {
	transport := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		TLSClientConfig:     &tls.Config{NextProtos: []string{"http/1.1"}},
		TLSNextProto:        map[string]func(string, *tls.Conn) http.RoundTripper{}, // non-nil and empty: no HTTP/2
		TLSHandshakeTimeout: 10 * time.Second,
		IdleConnTimeout:     90 * time.Second,
	}
	return &http.Client{Timeout: timeout, Transport: ntlmssp.Negotiator{RoundTripper: transport}}
}

// send queues a safety message without blocking; one goroutine per game sends them in order.
func (f *safetyFeed) send(eventID int64, safe bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	queue, senderRunning := f.waiting[eventID]
	if len(queue) >= safetyMaxQueue {
		log.Printf("liveSafety %d: queue full, dropped safe=%t", eventID, safe)
		return
	}
	f.waiting[eventID] = append(queue, safe)
	if !senderRunning {
		go f.sendQueued(eventID)
	}
}

// sendQueued delivers a game's waiting messages one by one, and ends when there are none left.
func (f *safetyFeed) sendQueued(eventID int64) {
	for {
		f.mu.Lock()
		queue := f.waiting[eventID]
		if len(queue) == 0 {
			delete(f.waiting, eventID)
			f.mu.Unlock()
			return
		}
		f.mu.Unlock()
		f.deliver(eventID, queue[0])
		f.mu.Lock()
		f.waiting[eventID] = f.waiting[eventID][1:]
		f.mu.Unlock()
	}
}

// deliver posts one message, retrying failures that may pass on a second try.
func (f *safetyFeed) deliver(eventID int64, safe bool) {
	for attempt := 1; ; attempt++ {
		worthRetrying, err := f.postSafety(eventID, safe)
		if err == nil {
			return
		}
		if !worthRetrying || attempt == safetyAttempts {
			log.Printf("liveSafety %d safe=%t: %v (attempt %d, giving up)", eventID, safe, err, attempt)
			return
		}
		log.Printf("liveSafety %d safe=%t: %v (attempt %d, retrying)", eventID, safe, err, attempt)
		time.Sleep(time.Duration(attempt) * f.retryWait)
	}
}

func (f *safetyFeed) postSafety(eventID int64, safe bool) (worthRetrying bool, err error) {
	return f.postJSON(context.Background(), f.url,
		safetyMessage{EventID: eventID, Safe: safe, SentBy: safetySentBy, SentAt: sentAtNow()})
}

// sentAtNow is the current UTC time as Ubiq wants it, e.g. 2026-12-10T21:12:38.451Z.
func sentAtNow() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000Z") }

// postJSON POSTs v as JSON. worthRetrying reports whether a failure may pass on a second try
// (a network error, a 5xx or a 429).
func (f *safetyFeed) postJSON(ctx context.Context, url string, v any) (worthRetrying bool, err error) {
	body, _ := json.Marshal(v)
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.SetBasicAuth(f.user, f.password) // only carries the credentials: the client turns them into NTLM
	res, err := f.http.Do(req)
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

// keepAlive POSTs to keepAliveURL now and then every keepAliveEvery until ctx ends (the game's last caller left).
// It logs the start, the first success, each change between failing and working, and the stop.
// recovered (may be nil) is called each time a send works after one or more failed.
func (f *safetyFeed) keepAlive(ctx context.Context, eventID int64, recovered func()) {
	log.Printf("keepAlive %d: caller connected, sending every %v", eventID, f.keepAliveEvery)
	var sent, failed int
	defer func() { log.Printf("keepAlive %d: caller gone, stopped (%d sent, %d failed)", eventID, sent, failed) }()
	ticker := time.NewTicker(f.keepAliveEvery)
	defer ticker.Stop()
	working := false // whether the last send worked
	for {
		_, err := f.postJSON(ctx, f.keepAliveURL, keepAliveMessage{EventID: eventID, SentBy: safetySentBy, SentAt: sentAtNow()})
		if ctx.Err() != nil {
			return // stopped mid-send: not counted
		}
		sent++
		switch {
		case err == nil && !working:
			log.Printf("keepAlive %d: ok", eventID)
			working = true
			if failed > 0 && recovered != nil {
				recovered()
			}
		case err != nil && (working || failed == 0):
			log.Printf("keepAlive %d: %v (failing; logged again when it works)", eventID, err)
			working = false
		}
		if err != nil {
			failed++
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// ubiqEventID is the game id as a Ubiq event id; ok is false for games that are not Ubiq events (the demo game "test").
func (g *game) ubiqEventID() (id int64, ok bool) {
	id, err := strconv.ParseInt(g.id, 10, 64)
	return id, err == nil
}

// startKeepAlive starts the game's keep-alive sender (its first caller connected). g.mu must be held.
func (g *game) startKeepAlive() {
	if liveSafety == nil || liveSafety.keepAliveEvery <= 0 || g.stopKeepAlive != nil {
		return
	}
	eventID, ok := g.ubiqEventID()
	if !ok {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	g.stopKeepAlive = cancel
	go liveSafety.keepAlive(ctx, eventID, func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if ctx.Err() == nil { // the caller is still connected
			g.sendSafetyToUbiq()
		}
	})
}

// endKeepAlive stops the game's keep-alive sender (its last caller left). g.mu must be held.
func (g *game) endKeepAlive() {
	if g.stopKeepAlive != nil {
		g.stopKeepAlive()
		g.stopKeepAlive = nil
	}
}

// callerPingTiming says how often to ping a caller's WebSocket, and how long to wait for the answer before closing it.
// With a short keep-alive, callers are pinged at that rate, so a caller that has gone (phone locked, network lost)
// stops the keep-alive within about two keep-alive intervals.
func callerPingTiming() (every, timeout time.Duration) {
	every = pingInterval
	if liveSafety != nil && liveSafety.keepAliveEvery > 0 && liveSafety.keepAliveEvery < every {
		every = max(liveSafety.keepAliveEvery, time.Second)
	}
	return every, max(every, 5*time.Second)
}

// setsSafety reports whether an event type sets the safety state in this period, as Rules.applyEvents does in
// web/static/rules.js: danger and safe always, and in regulation a goal or a penalty call (an arm going up).
func setsSafety(eventType, period string) bool {
	switch eventType {
	case "danger", "safe":
		return true
	case "goal", "penalty_called":
		return isRegulation(period)
	}
	return false
}

// recordSafety notes the safety state after a new event, and sends it to Ubiq when the event sets it (even to the
// same value) or changes it (an undo). g.mu must be held, which keeps a game's messages in log order.
// safetySet is the event's own flag: rules.js worked out that it set level 1. That covers what the type alone cannot
// tell (a scored penalty shot, a goal awarded by a review, the penalty of a lost coach's challenge).
func (g *game) recordSafety(eventType string, safetySet bool, state json.RawMessage) {
	before := g.safety
	safety, period := safetyAndPeriod(state)
	g.safety = safety
	if setsSafety(eventType, period) || safetySet || safety != before {
		g.sendSafetyToUbiq()
	}
}

// sendSafetyToUbiq queues the game's current safety state, if it has one and the game is a Ubiq event.
// Besides the events above, it is sent again when a caller connects (the game's caller count goes 0 -> 1) and when
// the keep-alive works again after failing: Ubiq heard nothing from us in between and may have moved on, and
// otherwise nothing would tell it the state until the next event that sets it. g.mu must be held.
func (g *game) sendSafetyToUbiq() {
	if liveSafety == nil || g.safety == "" {
		return
	}
	eventID, ok := g.ubiqEventID()
	if !ok {
		return
	}
	liveSafety.send(eventID, g.safety == "safe")
}
