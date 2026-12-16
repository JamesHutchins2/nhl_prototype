// Replays: recorded games played again as if live, for practice and testing. See ARCHITECTURE.md, "Replays".
//
// The replay runner (QLT's ops/replay) holds the recordings and streams them into the pricing pipeline. It cannot be
// reached from here, so it opens GET /replay/ws and everything goes over that: it sends the list of games and how each
// run stands; this server tells it to start, nudge or stop one.
//
// A run is one replay of a game, with its own game id "<game>-r<n>", so it has its own log and nothing of an earlier
// run mixes in. It starts when the caller's WebSocket for that id opens. Starting twice is harmless: the runner plays a
// run once and answers with how it stands.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/coder/websocket"
)

const (
	maxReplayMessageBytes = 1 << 20 // the catalogue is the runner's largest message
	maxReplayNudgeMillis  = 60_000
)

// validRunID: the game's id, then the run's number.
var validRunID = regexp.MustCompile(`^([A-Za-z0-9_-]+)-r([1-9][0-9]*)$`)

// splitRunID gives the game and the number of a run id; ok is false for any other game id.
func splitRunID(id string) (gameID string, number int, ok bool) {
	match := validRunID.FindStringSubmatch(id)
	if match == nil {
		return "", 0, false
	}
	number, err := strconv.Atoi(match[2])
	return match[1], number, err == nil
}

// replayGame is one recorded game the runner offers.
type replayGame struct {
	ID       string `json:"id"`
	Home     string `json:"home"`
	Away     string `json:"away"`
	PuckDrop int64  `json:"puckDrop"`          // when it was played (Unix ms)
	LastRun  int    `json:"lastRun,omitempty"` // the highest run number the runner has played
}

// How a run stands, as the runner says: "playing" (the countdown included), "ended", "stopped", "busy" (another run is
// playing, so it did not start) or "failed".
const replayPlaying = "playing"

type replayStatus struct {
	State    string
	PuckDrop int64 // when the puck drops in the replay, by this server's clock (Unix ms); 0 = not known
}

// replayHub is the link to the replay runner. mu is the last lock taken (after server.mu and game.mu).
type replayHub struct {
	account account

	creating sync.Mutex // one new run at a time, so two can't take the same number

	mu        sync.Mutex
	runner    *connection // nil = not connected
	catalogue []replayGame
	runs      map[string]replayStatus // the runs this runner connection has spoken of
}

func newReplayHub(account account) *replayHub {
	return &replayHub{account: account, runs: map[string]replayStatus{}}
}

// runnerMessage is every message the runner sends: "catalogue" or "status".
type runnerMessage struct {
	Type         string       `json:"type"`
	Games        []replayGame `json:"games"`
	Run          string       `json:"run"`
	State        string       `json:"state"`
	PuckDropInMs *int64       `json:"puckDropInMs"` // until the puck drops; below 0 once it has
}

// replayCommand is a message to the runner.
type replayCommand struct {
	Type string `json:"type"` // "start", "nudge" or "stop"
	Run  string `json:"run"`
	Ms   int64  `json:"ms,omitempty"` // nudge: how much further on the replay's clock goes (negative: back)
}

// tell queues a command for the runner; false when it isn't connected. Never blocks.
func (h *replayHub) tell(command replayCommand) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.runner == nil {
		return false
	}
	h.runner.queue(mustJSON(command))
	return true
}

// playing is the run playing now, "" for none. h.mu must be held.
func (h *replayHub) playing() string {
	for id, status := range h.runs {
		if status.State == replayPlaying {
			return id
		}
	}
	return ""
}

// message is what the caller's phone is told about its run.
func (h *replayHub) message(id string) []byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	status := h.runs[id]
	out := struct {
		Type         string `json:"type"` // "replay"
		Linked       bool   `json:"linked"`
		State        string `json:"state"` // "" until the runner has answered
		PuckDropInMs *int64 `json:"puckDropInMs,omitempty"`
	}{Type: "replay", Linked: h.runner != nil, State: status.State}
	if status.PuckDrop != 0 {
		in := status.PuckDrop - nowMillis()
		out.PuckDropInMs = &in
	}
	return mustJSON(out)
}

// replayCallerJoined: a caller's WebSocket joined this game. If it is a run, the runner is told to start it (it does so
// only the first time) and the phone is told how it stands. g.mu must be held.
func (s *server) replayCallerJoined(g *game, conn *connection) {
	if s.replays == nil {
		return
	}
	if _, _, ok := splitRunID(g.id); !ok {
		return
	}
	s.replays.tell(replayCommand{Type: "start", Run: g.id})
	conn.queue(s.replays.message(g.id))
}

// sendReplayStatus tells the callers of one run how it stands.
func (s *server) sendReplayStatus(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if g := s.games[id]; g != nil {
		g.mu.Lock()
		defer g.mu.Unlock()
		for caller := range g.callers {
			caller.queue(s.replays.message(id))
		}
	}
}

// openRuns lists the loaded games that are runs with a caller connected.
func (s *server) openRuns() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []string
	for id, g := range s.games {
		g.mu.Lock()
		if _, _, ok := splitRunID(id); ok && len(g.callers) > 0 {
			ids = append(ids, id)
		}
		g.mu.Unlock()
	}
	return ids
}

// ---------------------------------------------------------------- the runner's side

// handleReplayRunner serves GET /replay/ws. A new connection replaces the one before it.
func (s *server) handleReplayRunner(w http.ResponseWriter, r *http.Request) {
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return // Accept has already answered
	}
	defer ws.CloseNow()
	ws.SetReadLimit(maxReplayMessageBytes)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	conn := &connection{outbox: make(chan []byte, outboxSize), close: cancel}
	go writeMessages(ctx, cancel, ws, conn.outbox)
	go keepPinging(ctx, cancel, ws, pingInterval, pingInterval)

	h := s.replays
	defer func() {
		h.mu.Lock()
		gone := h.runner == conn
		if gone {
			h.runner = nil
		}
		h.mu.Unlock()
		if gone {
			log.Print("replay runner disconnected")
			for _, id := range s.openRuns() {
				s.sendReplayStatus(id)
			}
		}
	}()
	for {
		_, body, err := ws.Read(ctx)
		if err != nil {
			return
		}
		var message runnerMessage
		if json.Unmarshal(body, &message) != nil {
			continue
		}
		switch message.Type {
		case "catalogue": // always the first message: only now is the runner of any use
			h.connected(conn, message.Games)
			log.Printf("replay runner connected: %d games", len(message.Games))
			for _, id := range s.openRuns() { // phones already waiting on a run
				h.tell(replayCommand{Type: "start", Run: id})
			}
		case "status":
			if h.record(conn, message) {
				s.sendReplayStatus(message.Run)
			}
		}
	}
}

// connected takes over from any earlier runner connection. What was known of the runs goes: this runner says afresh.
func (h *replayHub) connected(conn *connection, games []replayGame) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.runner != nil && h.runner != conn {
		h.runner.close()
	}
	h.runner, h.runs = conn, map[string]replayStatus{}
	h.catalogue = nil
	for _, game := range games {
		if validGameID.MatchString(game.ID) && validTeamCode.MatchString(game.Home) && validTeamCode.MatchString(game.Away) {
			h.catalogue = append(h.catalogue, game)
		}
	}
}

// record keeps a status; false when it isn't from the current runner or names no run.
func (h *replayHub) record(conn *connection, message runnerMessage) bool {
	if _, _, ok := splitRunID(message.Run); !ok {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.runner != conn {
		return false
	}
	status := replayStatus{State: message.State}
	if message.PuckDropInMs != nil {
		status.PuckDrop = nowMillis() + *message.PuckDropInMs
	}
	h.runs[message.Run] = status
	return true
}

// ---------------------------------------------------------------- the pages' side

// handleReplayList serves GET /caller/replays and /trader/replays: the games, and the run playing now (null for none).
func (s *server) handleReplayList(w http.ResponseWriter, r *http.Request) {
	type run struct {
		ID   string `json:"id"`
		Home string `json:"home"`
		Away string `json:"away"`
	}
	list := struct {
		Linked  bool         `json:"linked"`
		Games   []replayGame `json:"games"`
		Playing *run         `json:"playing"`
	}{Games: []replayGame{}}
	h := s.replays
	h.mu.Lock()
	if h.runner != nil {
		list.Linked = true
		list.Games = append(list.Games, h.catalogue...)
		if id := h.playing(); id != "" {
			gameID, _, _ := splitRunID(id)
			if game, ok := h.game(gameID); ok {
				list.Playing = &run{ID: id, Home: game.Home, Away: game.Away}
			}
		}
	}
	h.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(list)
}

// game finds a game of the catalogue. h.mu must be held.
func (h *replayHub) game(id string) (replayGame, bool) {
	for _, game := range h.catalogue {
		if game.ID == id {
			return game, true
		}
	}
	return replayGame{}, false
}

// handleReplayCreate serves POST /caller/replays {"game": "<id>", "stopPlaying": bool}: a new run of a game, with the
// next number never used. It only makes the run's id and log; the run starts when the caller's page connects to it.
// 409 while another run is playing, unless stopPlaying is set: then that one is stopped.
func (s *server) handleReplayCreate(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Game        string `json:"game"`
		StopPlaying bool   `json:"stopPlaying"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&request); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	h := s.replays
	h.creating.Lock()
	defer h.creating.Unlock()
	h.mu.Lock()
	linked, playing := h.runner != nil, h.playing()
	recorded, known := h.game(request.Game)
	h.mu.Unlock()
	switch {
	case !linked:
		http.Error(w, "the replay service is offline", http.StatusServiceUnavailable)
		return
	case !known:
		http.Error(w, "no recording of this game", http.StatusNotFound)
		return
	case playing != "" && !request.StopPlaying:
		http.Error(w, "another replay is playing", http.StatusConflict)
		return
	}
	id, err := s.nextRunID(recorded)
	if err == nil {
		var g *game
		if g, err = s.joinGame(id, recorded.Home, recorded.Away, nil, false, 0); err == nil { // creates the log
			s.leaveGame(g, nil, false)
		}
	}
	if err != nil {
		log.Printf("replay of game %s: %v", recorded.ID, err)
		http.Error(w, "could not create the replay", http.StatusInternalServerError)
		return
	}
	if playing != "" {
		h.tell(replayCommand{Type: "stop", Run: playing})
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(gameInfo{ID: id, Home: recorded.Home, Away: recorded.Away})
}

// nextRunID is one past every run of the game that has a log here or that the runner has played.
func (s *server) nextRunID(game replayGame) (string, error) {
	entries, err := os.ReadDir(s.dataDir)
	if err != nil {
		return "", err
	}
	last := game.LastRun
	for _, entry := range entries {
		gameID, number, ok := splitRunID(strings.TrimSuffix(entry.Name(), ".jsonl"))
		if ok && gameID == game.ID {
			last = max(last, number)
		}
	}
	id := fmt.Sprintf("%s-r%d", game.ID, last+1)
	if !validGameID.MatchString(id) {
		return "", errors.New("the run's id is too long")
	}
	return id, nil
}

// handleReplayControl serves POST /caller/replay-control {"run", "action": "nudge" | "stop", "ms"}. 409 when that run
// isn't the one playing.
func (s *server) handleReplayControl(w http.ResponseWriter, r *http.Request) {
	var command struct {
		Run    string `json:"run"`
		Action string `json:"action"`
		Ms     int64  `json:"ms"`
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
	if err != nil || json.Unmarshal(body, &command) != nil ||
		(command.Action != "stop" && command.Action != "nudge") ||
		(command.Action == "nudge" && (command.Ms == 0 || max(command.Ms, -command.Ms) > maxReplayNudgeMillis)) {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	h := s.replays
	h.mu.Lock()
	playing := h.playing()
	h.mu.Unlock()
	if playing == "" || playing != command.Run {
		http.Error(w, "this replay is not playing", http.StatusConflict)
		return
	}
	if command.Action == "stop" {
		command.Ms = 0
	}
	if !h.tell(replayCommand{Type: command.Action, Run: command.Run, Ms: command.Ms}) {
		http.Error(w, "the replay service is offline", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
