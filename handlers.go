// HTTP and WebSocket handlers. Caller events arrive twice, on the WebSocket and by HTTP POST (identical JSON);
// the seq numbers make the second copy a harmless duplicate. See ARCHITECTURE.md, "Delivery".
package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
)

// pingInterval is how often a WebSocket is pinged. A variable so tests can shorten it.
var pingInterval = 15 * time.Second

const (
	writeTimeout = 5 * time.Second // a WebSocket that takes longer to accept a message is closed
	outboxSize   = 256             // messages waiting for a slow WebSocket before it is closed
)

var (
	validGameID   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)
	validTeamCode = regexp.MustCompile(`^[A-Z]{2,4}$`)
)

// gameParams reads and checks ?game=&home=&away=, answering 400 when they are bad.
func gameParams(w http.ResponseWriter, r *http.Request) (id, home, away string, ok bool) {
	query := r.URL.Query()
	id, home, away = query.Get("game"), query.Get("home"), query.Get("away")
	if !validGameID.MatchString(id) || !validTeamCode.MatchString(home) || !validTeamCode.MatchString(away) {
		http.Error(w, "bad game / home / away", http.StatusBadRequest)
		return "", "", "", false
	}
	return id, home, away, true
}

// afterSeqParam reads ?afterSeq= (a resuming caller's highest acknowledged seq); anything else counts as 0.
func afterSeqParam(r *http.Request) int64 {
	afterSeq, _ := strconv.ParseInt(r.URL.Query().Get("afterSeq"), 10, 64)
	return afterSeq
}

// handleWebSocket serves /caller/ws and /trader/ws. Callers send events; traders only receive.
func (s *server) handleWebSocket(isCaller bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, home, away, ok := gameParams(w, r)
		if !ok {
			return
		}
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return // Accept has already answered
		}
		defer ws.CloseNow()
		ws.SetReadLimit(maxMessageBytes)
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()

		conn := &connection{outbox: make(chan []byte, outboxSize), close: cancel}
		var afterSeq int64
		if isCaller {
			afterSeq = afterSeqParam(r)
		}
		g, err := s.joinGame(id, home, away, conn, isCaller, afterSeq)
		if err != nil {
			log.Printf("game %s: load: %v", id, err)
			ws.Close(websocket.StatusInternalError, "log unavailable")
			return
		}
		defer s.leaveGame(g, conn, isCaller)
		go writeMessages(ctx, cancel, ws, conn.outbox)
		every, timeout := pingInterval, pingInterval
		if isCaller {
			every, timeout = callerPingTiming()
		}
		go keepPinging(ctx, cancel, ws, every, timeout)

		for {
			_, message, err := ws.Read(ctx)
			if err != nil {
				return
			}
			if !isCaller {
				continue
			}
			if ids, ok := parseSeenReport(message); ok { // the phone has shown these prompts
				if err := g.markSeen(ids); err != nil {
					log.Printf("game %s: write: %v", id, err)
				}
				continue
			}
			event, err := parseEvent(message)
			if err != nil {
				continue // malformed: no ack
			}
			err = g.addEvent(event)
			if errors.Is(err, errSeqGap) {
				continue
			}
			if err != nil {
				log.Printf("game %s: write: %v", id, err)
				return // closing without an ack makes the caller send it again
			}
			conn.queue(ackMessage(event.Seq))
		}
	}
}

// handlePssWebSocket serves GET /pss/ws?game=<id>&afterSeq=<n>: the price selection service follows one game. It gets
// what a trader gets (the history, then each event, inbound message, seen report and caller status as it happens),
// but only for a game whose log already exists (404 otherwise: it never creates one, and it does not know the teams;
// the history's "game" names them), and its history resumes after afterSeq as a caller's does. It sends nothing.
func (s *server) handlePssWebSocket(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("game")
	if !validGameID.MatchString(id) {
		http.Error(w, "bad game", http.StatusBadRequest)
		return
	}
	if !s.hasLog(id) {
		http.Error(w, "no log for this game yet", http.StatusNotFound)
		return
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return // Accept has already answered
	}
	defer ws.CloseNow()
	ws.SetReadLimit(maxMessageBytes)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	conn := &connection{outbox: make(chan []byte, outboxSize), close: cancel}
	g, err := s.joinGame(id, "", "", conn, false, afterSeqParam(r)) // the log exists: its game line has the teams
	if err != nil {
		log.Printf("game %s: load: %v", id, err)
		ws.Close(websocket.StatusInternalError, "log unavailable")
		return
	}
	defer s.leaveGame(g, conn, false)
	go writeMessages(ctx, cancel, ws, conn.outbox)
	go keepPinging(ctx, cancel, ws, pingInterval, pingInterval)
	for {
		if _, _, err := ws.Read(ctx); err != nil {
			return
		}
	}
}

// hasLog says whether the game is loaded or has a log file with its game line in it.
func (s *server) hasLog(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.games[id] != nil {
		return true
	}
	info, err := os.Stat(filepath.Join(s.dataDir, id+".jsonl"))
	return err == nil && !info.IsDir() && info.Size() > 0
}

// handleEventPost serves POST /caller/event, the second channel for caller events: the body is the same event JSON
// sent on the WebSocket. 204 (no body) acknowledges it, 409 means an earlier seq is still missing.
func (s *server) handleEventPost(w http.ResponseWriter, r *http.Request) {
	id, home, away, ok := gameParams(w, r)
	if !ok {
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxMessageBytes))
	if err != nil {
		http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
		return
	}
	event, err := parseEvent(body)
	if err != nil {
		http.Error(w, "bad event: "+err.Error(), http.StatusBadRequest)
		return
	}
	g, err := s.joinGame(id, home, away, nil, false, 0)
	if err != nil {
		log.Printf("game %s: load: %v", id, err)
		http.Error(w, "log unavailable", http.StatusInternalServerError)
		return
	}
	defer s.leaveGame(g, nil, false)
	err = g.addEvent(event)
	if errors.Is(err, errSeqGap) {
		w.WriteHeader(http.StatusConflict)
		return
	}
	if err != nil {
		log.Printf("game %s: write: %v", id, err)
		http.Error(w, "log write failed", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleHistory serves GET /caller/history: the caller's history message over HTTP, for when the WebSocket can't
// connect. It lets the HTTP event channel start on its own.
func (s *server) handleHistory(w http.ResponseWriter, r *http.Request) {
	id, home, away, ok := gameParams(w, r)
	if !ok {
		return
	}
	g, err := s.joinGame(id, home, away, nil, false, 0)
	if err != nil {
		log.Printf("game %s: load: %v", id, err)
		http.Error(w, "log unavailable", http.StatusInternalServerError)
		return
	}
	defer s.leaveGame(g, nil, false)
	g.mu.Lock()
	history := g.history(afterSeqParam(r))
	g.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(history)
}

// writeMessages sends a connection's queued messages, one at a time, until the connection ends.
func writeMessages(ctx context.Context, cancel context.CancelFunc, ws *websocket.Conn, outbox <-chan []byte) {
	for {
		select {
		case <-ctx.Done():
			return
		case message := <-outbox:
			writeCtx, done := context.WithTimeout(ctx, writeTimeout)
			err := ws.Write(writeCtx, websocket.MessageText, message)
			done()
			if err != nil {
				cancel()
				return
			}
		}
	}
}

// keepPinging pings the WebSocket every `every`; no answer within `timeout` closes it.
func keepPinging(ctx context.Context, cancel context.CancelFunc, ws *websocket.Conn, every, timeout time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pingCtx, done := context.WithTimeout(ctx, timeout)
			err := ws.Ping(pingCtx)
			done()
			if err != nil {
				cancel()
				return
			}
		}
	}
}

// ---------------------------------------------------------------- log downloads

// handleLogList serves GET /trader/logs/: the ids of every game that has a log.
func (s *server) handleLogList(w http.ResponseWriter, r *http.Request) {
	entries, err := os.ReadDir(s.dataDir)
	if err != nil {
		log.Printf("logs: %v", err)
		http.Error(w, "cannot read logs", http.StatusInternalServerError)
		return
	}
	ids := []string{}
	for _, entry := range entries {
		if id, ok := strings.CutSuffix(entry.Name(), ".jsonl"); ok && !entry.IsDir() && validGameID.MatchString(id) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(ids)
}

// handleLogFile serves GET /trader/logs/<game>.jsonl: one raw log file.
func (s *server) handleLogFile(w http.ResponseWriter, r *http.Request) {
	id, ok := strings.CutSuffix(r.PathValue("file"), ".jsonl")
	if !ok || !validGameID.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	http.ServeFile(w, r, filepath.Join(s.dataDir, id+".jsonl"))
}
