// One game: its log file, the connections watching it, and appending new events.
//
// Games are loaded from their log file when the first connection arrives and closed when the last one leaves.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
)

// connection is one open WebSocket. Messages wait in outbox until its writer goroutine sends them.
type connection struct {
	outbox chan []byte
	close  context.CancelFunc
}

// queue adds a message without blocking. A connection that has fallen so far behind that its outbox is full is closed.
func (c *connection) queue(message []byte) {
	select {
	case c.outbox <- message:
	default:
		c.close()
	}
}

// loggedEvent is one event line of the log, kept in memory to send as history.
type loggedEvent struct {
	seq  int64
	line []byte
}

// game is one loaded game. Every field is guarded by mu.
type game struct {
	mu      sync.Mutex
	id      string
	info    gameInfo // the game line: id and team codes (the price selection service learns the teams from it)
	logFile *os.File
	events  []loggedEvent // every event line of the log, in order
	lastSeq int64         // highest seq in the log
	safety  string        // state.safety after the last event: "", "danger" or "safe" (for the live safety feed)

	inbound []loggedInbound  // every inbound message of the log (prompts and withdrawals), in order; see inbound.go
	seen    map[string]int64 // prompt id -> when the caller's phone first showed it

	connections int // everything using the game, HTTP requests included; at 0 the game is closed
	callers     map[*connection]bool
	traders     map[*connection]bool

	stopKeepAlive context.CancelFunc // stops the Ubiq keep-alive sender; nil when none runs (see livesafety.go)
}

// errOldLogFormat: the log file was written by the old short-code format (see scripts/convert_logs).
var errOldLogFormat = errors.New("log file is in the old short-code format")

// loadGame opens $dataDir/<id>.jsonl (creating it with its game line if new) and reads it into memory.
func loadGame(dataDir, id, home, away string) (*game, error) {
	file, err := os.OpenFile(filepath.Join(dataDir, id+".jsonl"), os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	contents, err := io.ReadAll(file)
	if err != nil {
		file.Close()
		return nil, err
	}

	// A new file starts with the game line. A file that does not end in a newline was cut off mid-write
	// (a crash): end the partial line, so the next event starts on a line of its own.
	var toAppend []byte
	if len(contents) == 0 {
		toAppend = append(mustJSON(gameLine{Game: gameInfo{ID: id, Home: home, Away: away}, CreatedAt: nowMillis()}), '\n')
	} else if contents[len(contents)-1] != '\n' {
		toAppend = []byte("\n")
	}
	if toAppend != nil {
		if _, err := file.Write(toAppend); err != nil {
			file.Close()
			return nil, err
		}
		if err := file.Sync(); err != nil {
			file.Close()
			return nil, err
		}
	}

	g := &game{id: id, info: gameInfo{ID: id, Home: home, Away: away}, logFile: file, callers: map[*connection]bool{},
		traders: map[*connection]bool{}, seen: map[string]int64{}}
	unreadable := 0
	for _, line := range bytes.Split(contents, []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var event struct {
			Seq   int64           `json:"seq"`
			Type  string          `json:"type"`
			Game  json.RawMessage `json:"game"`
			State json.RawMessage `json:"state"`

			Inbound json.RawMessage `json:"inbound"` // an inbound message's line
			Seen    *seenRecord     `json:"seen"`    // a prompt reached the caller's phone

			OldMeta json.RawMessage `json:"meta"` // only in logs written by the old short-code format
			OldSeq  *int64          `json:"s"`
		}
		switch {
		case json.Unmarshal(line, &event) != nil:
			unreadable++
		case event.OldMeta != nil || event.OldSeq != nil:
			// Appending to it would mix two formats and restart the seqs at 1. Refuse until it is converted.
			file.Close()
			return nil, fmt.Errorf("%w: run scripts/convert_logs on it first", errOldLogFormat)
		case event.Game != nil:
			// the game line: its teams win over the ones this load was asked with
			var info gameInfo
			if json.Unmarshal(event.Game, &info) == nil && info.Home != "" && info.Away != "" {
				g.info = gameInfo{ID: id, Home: info.Home, Away: info.Away}
			}
		case event.Inbound != nil:
			var inbound Inbound
			if json.Unmarshal(event.Inbound, &inbound) != nil || inbound.ID == "" {
				unreadable++
				break
			}
			g.inbound = append(g.inbound, loggedInbound{id: inbound.ID, isPrompt: inbound.Prompt != nil, line: event.Inbound})
		case event.Seen != nil:
			g.seen[event.Seen.ID] = event.Seen.At
		case event.Seq <= 0 || event.Type == "":
			unreadable++
		default:
			g.events = append(g.events, loggedEvent{seq: event.Seq, line: line})
			g.lastSeq = max(g.lastSeq, event.Seq)
			g.safety, _ = safetyAndPeriod(event.State)
		}
	}
	if unreadable > 0 {
		// Kept in the file, skipped here.
		log.Printf("game %s: skipped %d unreadable log lines", id, unreadable)
	}
	return g, nil
}

// sendToTraders queues a message for every trader watching the game.
func (g *game) sendToTraders(message []byte) {
	for trader := range g.traders {
		trader.queue(message)
	}
}

// history builds the history message. A caller resuming with afterSeq = its highest acknowledged seq gets only the
// events after it, if the log goes that far; otherwise (and for traders, afterSeq = 0) it gets every event.
// Inbound messages are always sent in full: there are few, and the phone may have missed any of them.
func (g *game) history(afterSeq int64) []byte {
	first := 0
	if afterSeq > 0 && afterSeq <= g.lastSeq {
		first = len(g.events)
		for first > 0 && g.events[first-1].seq > afterSeq {
			first--
		}
	} else {
		afterSeq = 0
	}
	lines := make([]json.RawMessage, 0, len(g.events)-first)
	for _, event := range g.events[first:] {
		lines = append(lines, event.line)
	}
	inbound := make([]json.RawMessage, 0, len(g.inbound))
	for _, message := range g.inbound {
		inbound = append(inbound, message.line)
	}
	return mustJSON(historyMessage{
		Type:            "history",
		Game:            g.info,
		ServerTime:      nowMillis(),
		CallerConnected: len(g.callers) > 0,
		ResumedAfterSeq: afterSeq,
		Events:          lines,
		Inbound:         inbound,
		Seen:            g.seen,
	})
}

// errSeqGap: the event skips a seq. Events come on two channels (WebSocket and HTTP), so a later one can overtake
// an earlier one. It is not acknowledged, and the caller sends it again after the missing one.
var errSeqGap = errors.New("seq gap")

// addEvent appends a new caller event to the log and passes it on.
// nil means acknowledge it (also for a duplicate); errSeqGap means ignore it; any other error means the log write failed.
func (g *game) addEvent(event Event) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if event.Seq <= g.lastSeq {
		return nil // a duplicate: a resend, or the copy from the other channel
	}
	if event.Seq != g.lastSeq+1 {
		return errSeqGap
	}
	event.ReceivedAt = nowMillis()
	line := mustJSON(event)
	if _, err := g.logFile.Write(append(line, '\n')); err != nil {
		return err
	}
	g.lastSeq = event.Seq
	g.events = append(g.events, loggedEvent{seq: event.Seq, line: line})
	g.sendToTraders(eventMessage(line))
	g.recordSafety(event.Type, event.SafetySet, event.State)
	return g.logFile.Sync()
}

// ---------------------------------------------------------------- the server's loaded games

// joinGame loads the game if needed and registers a user of it. conn == nil means an HTTP request, which only keeps
// the game loaded while it runs. A WebSocket is also sent its history (see game.history for afterSeq).
func (s *server) joinGame(id, home, away string, conn *connection, isCaller bool, afterSeq int64) (*game, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := s.games[id]
	if g == nil {
		var err error
		if g, err = loadGame(s.dataDir, id, home, away); err != nil {
			return nil, err
		}
		s.games[id] = g
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.connections++
	switch {
	case conn == nil:
		return g, nil
	case isCaller:
		g.callers[conn] = true
		if len(g.callers) == 1 {
			g.sendToTraders(callerStatusMessage(true))
			g.startKeepAlive()
			g.sendSafetyToUbiq() // the caller is (back): tell Ubiq the state in force, see sendSafetyToUbiq
		}
	default:
		g.traders[conn] = true
	}
	conn.queue(g.history(afterSeq))
	if isCaller {
		s.replayCallerJoined(g, conn)
	}
	return g, nil
}

// leaveGame undoes joinGame, closing the game when nothing uses it any more.
func (s *server) leaveGame(g *game, conn *connection, isCaller bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g.mu.Lock()
	defer g.mu.Unlock()
	g.connections--
	switch {
	case conn == nil:
	case isCaller:
		delete(g.callers, conn)
		if len(g.callers) == 0 {
			g.sendToTraders(callerStatusMessage(false))
			g.endKeepAlive()
		}
	default:
		delete(g.traders, conn)
	}
	if g.connections == 0 {
		g.logFile.Close()
		delete(s.games, g.id)
	}
}
