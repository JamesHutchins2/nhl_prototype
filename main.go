// NHL Caller server: a dumb, durable relay. See ARCHITECTURE.md.
//
// Authenticate, validate, dedupe by sequence number, append to the per-game
// log, fsync, broadcast to traders, ack. No game logic lives here. Caller
// events arrive twice, on the WebSocket and by HTTP POST (same bytes).
package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata"
	"unicode/utf8"

	"github.com/coder/websocket"
)

//go:embed web
var webFS embed.FS

// Package var so tests can override it.
var pingInterval = 15 * time.Second

const (
	writeTimeout = 5 * time.Second
	outQueueSize = 256
	readLimit    = 1024
	maxZBytes    = 200
	cookieMaxAge = 34560000 // 400 days
)

var (
	reGame = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)
	reTeam = regexp.MustCompile(`^[A-Z]{2,4}$`)
	codes  = map[string]bool{
		"LA": true, "LH": true, "U": true, "D1": true, "D0": true, "H": true, "A": true,
		"DPH1": true, "DPH0": true, "DPA1": true, "DPA0": true,
		"DPH2": true, "DPH4": true, "DPH5": true, "DPA2": true, "DPA4": true, "DPA5": true, "GH": true, "GA": true, "RV1": true, "RV0": true, "PL1": true, "PL0": true, "GPH1": true, "GPH0": true, "GPA1": true, "GPA0": true, "SH": true, "SA": true, "SS": true, "SY": true, "SN": true,
		"Q1": true, "Q2": true, "Q3": true, "Q4": true, "Q5": true,
	}
)

func nowMs() int64 { return time.Now().UnixMilli() }

// ---------------------------------------------------------------- auth

type role struct {
	name, user, pass string
	token            string // expected cookie value
}

func newRole(name, user, pass string) role {
	m := hmac.New(sha256.New, []byte(pass))
	m.Write([]byte(name + ":" + user))
	return role{name: name, user: user, pass: pass, token: hex.EncodeToString(m.Sum(nil))}
}

func ctEq(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

// authorized reports whether r carries a valid cookie or Basic creds for the
// role; on a valid Basic login it also sets the cookie.
func (ro role) authorized(w http.ResponseWriter, r *http.Request) bool {
	cookie := "a_" + ro.name
	if c, err := r.Cookie(cookie); err == nil && ctEq(c.Value, ro.token) {
		return true
	}
	u, p, ok := r.BasicAuth()
	if !ok || !(ctEq(u, ro.user) && ctEq(p, ro.pass)) {
		return false
	}
	http.SetCookie(w, &http.Cookie{
		Name: cookie, Value: ro.token, Path: "/", MaxAge: cookieMaxAge,
		HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
	})
	return true
}

func (ro role) wrap(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !ro.authorized(w, r) {
			w.Header().Set("WWW-Authenticate", `Basic realm="`+ro.name+`", charset="UTF-8"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// ---------------------------------------------------------------- game hub

type client struct {
	out    chan []byte
	cancel context.CancelFunc
}

// send queues b without blocking; a full queue drops the connection.
func (c *client) send(b []byte) {
	select {
	case c.out <- b:
	default:
		c.cancel()
	}
}

// game is one loaded log. All fields are guarded by mu.
type game struct {
	mu      sync.Mutex
	id      string
	f       *os.File
	hist    [][]byte // every parseable line of the log, in order (incl. meta)
	seqs    []int64  // seq of each hist line (0 for meta); increasing
	last    int64    // max seq in the log
	d       string   // danger state after the last event: "", "D" or "S" (live safety feed)
	conns   int
	callers int
	traders map[*client]bool
	ka      context.CancelFunc // stops the Ubiq keep-alive sender; nil = none (see livesafety.go)
}

// loadGame opens (creating if needed) $dir/<id>.jsonl and reads it into memory.
func loadGame(dir, id, h, a string) (*game, error) {
	f, err := os.OpenFile(filepath.Join(dir, id+".jsonl"), os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(f)
	if err != nil {
		f.Close()
		return nil, err
	}
	g := &game{id: id, f: f, traders: map[*client]bool{}}
	var fix []byte
	if len(data) == 0 {
		type gha struct {
			G string `json:"g"`
			H string `json:"h"`
			A string `json:"a"`
		}
		meta, _ := json.Marshal(struct {
			Meta gha   `json:"meta"`
			R    int64 `json:"r"`
		}{gha{id, h, a}, nowMs()})
		g.hist = append(g.hist, meta)
		g.seqs = append(g.seqs, 0)
		fix = append(meta[:len(meta):len(meta)], '\n')
	} else if data[len(data)-1] != '\n' {
		fix = []byte("\n") // crash mid-write: terminate the partial line
	}
	if fix != nil {
		if _, err := f.Write(fix); err != nil {
			f.Close()
			return nil, err
		}
		if err := f.Sync(); err != nil {
			f.Close()
			return nil, err
		}
	}
	for _, line := range bytes.Split(data, []byte("\n")) {
		var v struct {
			S int64           `json:"s"`
			Z json.RawMessage `json:"z"`
		}
		if len(line) == 0 || json.Unmarshal(line, &v) != nil {
			continue
		}
		g.hist = append(g.hist, line)
		g.seqs = append(g.seqs, v.S)
		g.last = max(g.last, v.S)
		if v.Z != nil {
			g.d, _ = dangerOf(v.Z)
		}
	}
	return g, nil
}

func (g *game) broadcast(b []byte) {
	for c := range g.traders {
		c.send(b)
	}
}

// histMsg lists the log. A caller resuming with since = its highest acked seq
// gets only the lines after it (and "from":since) if the log reaches that far;
// otherwise, and for traders (since = 0), the whole log.
func (g *game) histMsg(since int64) []byte {
	i := 0
	if since > 0 && since <= g.last {
		i = len(g.hist)
		for i > 0 && g.seqs[i-1] > since {
			i--
		}
	} else {
		since = 0
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, `{"k":"hist","now":%d,"caller":%t`, nowMs(), g.callers > 0)
	if since > 0 {
		fmt.Fprintf(&b, `,"from":%d`, since)
	}
	b.WriteString(`,"ev":[`)
	b.Write(bytes.Join(g.hist[i:], []byte(",")))
	b.WriteString("]}")
	return b.Bytes()
}

func callerMsg(on bool) []byte {
	return fmt.Appendf(nil, `{"k":"caller","on":%t,"r":%d}`, on, nowMs())
}

type inEvent struct {
	S *int64          `json:"s"`
	E string          `json:"e"`
	T *int64          `json:"t"`
	X *int64          `json:"x"`
	Z json.RawMessage `json:"z"`
}

// logLine fixes the field order of a log line.
type logLine struct {
	S int64           `json:"s"`
	E string          `json:"e"`
	T int64           `json:"t"`
	R int64           `json:"r"`
	X *int64          `json:"x,omitempty"`
	Z json.RawMessage `json:"z"`
}

// parseEvent validates a caller frame; ok=false means ignore it (no ack).
// A frame is text `s,e,t,x,z`: x is empty unless e is U, z is the rest of the
// frame (the state snapshot, opaque here, logged as a JSON string). legacy:
// the frame is a JSON object, sent by a caller page cached from before.
func parseEvent(b []byte) (ev inEvent, legacy, ok bool) {
	if len(b) > 0 && b[0] == '{' {
		ev, ok = parseJSONEvent(b)
		return ev, true, ok
	}
	f := strings.SplitN(string(b), ",", 5)
	if len(f) != 5 || !codes[f[1]] || f[4] == "" || !utf8.ValidString(f[4]) {
		return ev, false, false
	}
	sq, err1 := strconv.ParseInt(f[0], 10, 64)
	t, err2 := strconv.ParseInt(f[2], 10, 64)
	if err1 != nil || err2 != nil || sq <= 0 {
		return ev, false, false
	}
	if f[3] != "" {
		x, err := strconv.ParseInt(f[3], 10, 64)
		if err != nil {
			return ev, false, false
		}
		ev.X = &x
	}
	if (f[1] == "U") != (ev.X != nil) || (ev.X != nil && *ev.X <= 0) {
		return ev, false, false
	}
	z, _ := json.Marshal(f[4])
	if len(z) > maxZBytes {
		return ev, false, false
	}
	ev.S, ev.E, ev.T, ev.Z = &sq, f[1], &t, z
	return ev, false, true
}

// parseJSONEvent: the legacy frame {"s":..,"e":..,"t":..,"x":..,"z":{..}}.
func parseJSONEvent(b []byte) (ev inEvent, ok bool) {
	if json.Unmarshal(b, &ev) != nil || ev.S == nil || *ev.S <= 0 || ev.T == nil || !codes[ev.E] {
		return ev, false
	}
	if (ev.E == "U") != (ev.X != nil) || (ev.X != nil && *ev.X <= 0) {
		return ev, false
	}
	var z bytes.Buffer
	if json.Compact(&z, ev.Z) != nil || z.Len() > maxZBytes || z.Len() == 0 || z.Bytes()[0] != '{' {
		return ev, false
	}
	ev.Z = z.Bytes()
	return ev, true
}

// errGap: the event skips a seq. Events arrive on two channels (WebSocket and
// HTTP), so a later one can overtake an earlier one; it is not acked and the
// caller resends it after the missing one.
var errGap = errors.New("seq gap")

// event appends a new caller event; nil means ack it (also for a duplicate).
// errGap means ignore it (no ack); any other error means the log write failed.
func (g *game) event(ev inEvent) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if *ev.S <= g.last {
		return nil // duplicate (resend, or the copy from the other channel)
	}
	if *ev.S != g.last+1 {
		return errGap
	}
	line, err := json.Marshal(logLine{S: *ev.S, E: ev.E, T: *ev.T, R: nowMs(), X: ev.X, Z: ev.Z})
	if err != nil {
		return err
	}
	if _, err := g.f.Write(append(line, '\n')); err != nil {
		return err
	}
	g.last = *ev.S
	g.hist = append(g.hist, line)
	g.seqs = append(g.seqs, *ev.S)
	g.broadcast(append(append([]byte(`{"k":"ev","ev":`), line...), '}'))
	g.safety(ev.E, ev.Z)
	return g.f.Sync()
}

// ackMsg: the WebSocket ack is the bare seq; legacy frames get the old form.
func ackMsg(s int64, legacy bool) []byte {
	if legacy {
		return fmt.Appendf(nil, `{"k":"ack","s":%d}`, s)
	}
	return strconv.AppendInt(nil, s, 10)
}

// ---------------------------------------------------------------- server

type server struct {
	dataDir        string
	caller, trader role

	ubiq ubiqAPI // schedule source; no user = not configured

	mu    sync.Mutex // guards games; lock order: server.mu then game.mu
	games map[string]*game
}

func newServer(dataDir string, caller, trader role) *server {
	return &server{dataDir: dataDir, caller: caller, trader: trader, games: map[string]*game{},
		ubiq: ubiqAPI{url: ubiqEventURL, client: &http.Client{Timeout: 10 * time.Second}}}
}

// join registers a connection (c == nil: an HTTP request) and queues its hist;
// since is a resuming caller's highest acked seq (see histMsg).
func (s *server) join(id, h, a string, c *client, isCaller bool, since int64) (*game, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := s.games[id]
	if g == nil {
		var err error
		if g, err = loadGame(s.dataDir, id, h, a); err != nil {
			return nil, err
		}
		s.games[id] = g
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.conns++
	switch {
	case c == nil: // HTTP request: only keeps the game loaded while it runs
		return g, nil
	case isCaller:
		g.callers++
		if g.callers == 1 {
			g.broadcast(callerMsg(true))
			g.startKeepAlive()
			g.sendSafety() // (re)connected: tell Ubiq the state in force, see sendSafety
		}
	default:
		g.traders[c] = true
	}
	c.send(g.histMsg(since))
	return g, nil
}

func (s *server) leave(g *game, c *client, isCaller bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g.mu.Lock()
	defer g.mu.Unlock()
	g.conns--
	switch {
	case c == nil: // HTTP request
	case isCaller:
		g.callers--
		if g.callers == 0 {
			g.broadcast(callerMsg(false))
			g.stopKeepAlive()
		}
	default:
		delete(g.traders, c)
	}
	if g.conns == 0 {
		g.f.Close()
		delete(s.games, g.id)
	}
}

// gameParams reads and validates ?g=&h=&a=, writing a 400 when they are bad.
func gameParams(w http.ResponseWriter, r *http.Request) (id, h, a string, ok bool) {
	q := r.URL.Query()
	id, h, a = q.Get("g"), q.Get("h"), q.Get("a")
	if !reGame.MatchString(id) || !reTeam.MatchString(h) || !reTeam.MatchString(a) {
		http.Error(w, "bad g/h/a", http.StatusBadRequest)
		return "", "", "", false
	}
	return id, h, a, true
}

func (s *server) handleWS(isCaller bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, h, a, ok := gameParams(w, r)
		if !ok {
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return // Accept already wrote the response
		}
		defer conn.CloseNow()
		conn.SetReadLimit(readLimit)
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()

		c := &client{out: make(chan []byte, outQueueSize), cancel: cancel}
		var since int64
		if isCaller {
			since, _ = strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
		}
		g, err := s.join(id, h, a, c, isCaller, since)
		if err != nil {
			log.Printf("game %s: load: %v", id, err)
			conn.Close(websocket.StatusInternalError, "log unavailable")
			return
		}
		defer s.leave(g, c, isCaller)
		go writer(ctx, cancel, conn, c.out)
		every, timeout := pingInterval, pingInterval
		if isCaller {
			every, timeout = callerPing()
		}
		go pinger(ctx, cancel, conn, every, timeout)

		for {
			_, b, err := conn.Read(ctx)
			if err != nil {
				return
			}
			if !isCaller {
				continue // traders only receive
			}
			ev, legacy, ok := parseEvent(b)
			if !ok {
				continue
			}
			err = g.event(ev)
			if errors.Is(err, errGap) {
				continue
			}
			if err != nil {
				log.Printf("game %s: write: %v", id, err)
				return
			}
			c.send(ackMsg(*ev.S, legacy))
		}
	}
}

// handlePost is the redundant HTTP channel for caller events: the body is the
// exact frame also sent on the WebSocket. 204 (no body) = ack of that seq.
func (s *server) handlePost(w http.ResponseWriter, r *http.Request) {
	id, h, a, ok := gameParams(w, r)
	if !ok {
		return
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, readLimit))
	if err != nil {
		http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
		return
	}
	ev, _, ok := parseEvent(b)
	if !ok {
		http.Error(w, "bad event", http.StatusBadRequest)
		return
	}
	g, err := s.join(id, h, a, nil, false, 0)
	if err != nil {
		log.Printf("game %s: load: %v", id, err)
		http.Error(w, "log unavailable", http.StatusInternalServerError)
		return
	}
	defer s.leave(g, nil, false)
	err = g.event(ev)
	if errors.Is(err, errGap) {
		w.WriteHeader(http.StatusConflict) // no body: the status says it all
		return
	}
	if err != nil {
		log.Printf("game %s: write: %v", id, err)
		http.Error(w, "log write failed", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleHist serves the caller's hist over HTTP (same message and since rule as
// the WebSocket), for when the WebSocket can't connect: it lets the HTTP event
// channel start on its own.
func (s *server) handleHist(w http.ResponseWriter, r *http.Request) {
	id, h, a, ok := gameParams(w, r)
	if !ok {
		return
	}
	since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
	g, err := s.join(id, h, a, nil, false, 0)
	if err != nil {
		log.Printf("game %s: load: %v", id, err)
		http.Error(w, "log unavailable", http.StatusInternalServerError)
		return
	}
	defer s.leave(g, nil, false)
	g.mu.Lock()
	b := g.histMsg(since)
	g.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b)
}

func writer(ctx context.Context, cancel context.CancelFunc, conn *websocket.Conn, out <-chan []byte) {
	for {
		select {
		case <-ctx.Done():
			return
		case b := <-out:
			wctx, done := context.WithTimeout(ctx, writeTimeout)
			err := conn.Write(wctx, websocket.MessageText, b)
			done()
			if err != nil {
				cancel()
				return
			}
		}
	}
}

// pinger pings conn every `every`; no pong within `timeout` closes it.
func pinger(ctx context.Context, cancel context.CancelFunc, conn *websocket.Conn, every, timeout time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			pctx, done := context.WithTimeout(ctx, timeout)
			err := conn.Ping(pctx)
			done()
			if err != nil {
				cancel()
				return
			}
		}
	}
}

// ---------------------------------------------------------------- logs

func (s *server) handleLogList(w http.ResponseWriter, r *http.Request) {
	entries, err := os.ReadDir(s.dataDir)
	if err != nil {
		log.Printf("logs: %v", err)
		http.Error(w, "cannot read logs", http.StatusInternalServerError)
		return
	}
	ids := []string{}
	for _, e := range entries {
		if id, ok := strings.CutSuffix(e.Name(), ".jsonl"); ok && !e.IsDir() && reGame.MatchString(id) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(ids)
}

func (s *server) handleLogFile(w http.ResponseWriter, r *http.Request) {
	id, ok := strings.CutSuffix(r.PathValue("file"), ".jsonl")
	if !ok || !reGame.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	http.ServeFile(w, r, filepath.Join(s.dataDir, id+".jsonl"))
}

// ---------------------------------------------------------------- schedule

// The schedule comes from Ubiq's /event API (HTTP Basic, so fetched here and
// not by the browser). Its from/to are UTC dates, `to` cut at its midnight.
const ubiqEventURL = "https://api.ubiqanalytics.com/event/"

// eastern is the NHL's schedule day (tzdata is embedded: the runtime image has none).
var eastern = func() *time.Location {
	l, err := time.LoadLocation("America/New_York")
	if err != nil {
		panic(err)
	}
	return l
}()

type ubiqAPI struct {
	url, user, pass string
	client          *http.Client
}

type ubiqEvent struct {
	ID          int64 `json:"id"`
	Competition struct {
		Name string `json:"name"`
	} `json:"competition"`
	StartTime    string `json:"startTime"` // e.g. 2026-12-11T00:07:00.0000000Z
	State        string `json:"state"`     // PENDING, STARTED, FINAL, …
	Rot          int64  `json:"rotationNumber"`
	Participants []struct {
		Priority  int    `json:"priority"` // 1 = away, 2 = home ("away at home")
		ShortName string `json:"shortName"`
	} `json:"participants"`
}

func (u ubiqAPI) events(ctx context.Context, from, to time.Time) ([]ubiqEvent, error) {
	q := url.Values{"from": {from.Format(time.DateOnly)}, "to": {to.Format(time.DateOnly)}, "sport": {"hockey"}}
	req, err := http.NewRequestWithContext(ctx, "GET", u.url+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(u.user, u.pass)
	res, err := u.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", res.StatusCode)
	}
	var evs []ubiqEvent
	if err := json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&evs); err != nil {
		return nil, fmt.Errorf("bad response: %w", err)
	}
	return evs, nil
}

// schedGame is one game on the schedule page. Team codes are Ubiq's (the
// browser maps them to the codes the pages use); id is the Ubiq event id,
// which is also the game id (log name).
type schedGame struct {
	ID  string `json:"id"`
	H   string `json:"h"`
	A   string `json:"a"`
	T   int64  `json:"t"` // start, Unix ms
	St  string `json:"st"`
	Rot int64  `json:"rot"`
}

// scheduleGames keeps the NHL games of the Eastern day `day`, plus any still
// under way from an earlier day, ordered by start then rotation number.
func scheduleGames(evs []ubiqEvent, day string) []schedGame {
	games := []schedGame{}
	for _, e := range evs {
		if e.Competition.Name != "NHL" || e.ID <= 0 || len(e.Participants) != 2 {
			continue
		}
		t, err := time.Parse(time.RFC3339, e.StartTime)
		if err != nil || (t.In(eastern).Format(time.DateOnly) != day && e.State != "STARTED") {
			continue
		}
		p := e.Participants
		if p[0].Priority > p[1].Priority {
			p[0], p[1] = p[1], p[0]
		}
		a, h := strings.ToUpper(strings.TrimSpace(p[0].ShortName)), strings.ToUpper(strings.TrimSpace(p[1].ShortName))
		if !reTeam.MatchString(h) || !reTeam.MatchString(a) {
			continue
		}
		games = append(games, schedGame{ID: strconv.FormatInt(e.ID, 10), H: h, A: a, T: t.UnixMilli(), St: e.State, Rot: e.Rot})
	}
	sort.SliceStable(games, func(i, j int) bool {
		if games[i].T != games[j].T {
			return games[i].T < games[j].T
		}
		return games[i].Rot < games[j].Rot
	})
	return games
}

// handleSchedule: today's NHL games (Eastern day) from Ubiq, as
// {"date":"2026-12-10","games":[{"id","h","a","t","st","rot"}…]}.
func (s *server) handleSchedule(w http.ResponseWriter, r *http.Request) {
	if s.ubiq.user == "" {
		http.Error(w, "Ubiq API not configured", http.StatusServiceUnavailable)
		return
	}
	now := time.Now().In(eastern)
	day := now.Format(time.DateOnly)
	// Yesterday (games still running past midnight) through tomorrow's UTC day (tonight's games, UTC).
	evs, err := s.ubiq.events(r.Context(), now.AddDate(0, 0, -1), now.AddDate(0, 0, 2))
	if err != nil {
		log.Printf("schedule: ubiq: %v", err)
		http.Error(w, "Ubiq: "+err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(struct {
		Date  string      `json:"date"`
		Games []schedGame `json:"games"`
	}{day, scheduleGames(evs, day)})
}

// ---------------------------------------------------------------- routes

func static(dir string) http.Handler {
	sub, err := fs.Sub(webFS, "web/"+dir)
	if err != nil {
		panic(err)
	}
	fsrv := http.StripPrefix("/"+dir, http.FileServer(http.FS(sub)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		fsrv.ServeHTTP(w, r)
	})
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") })
	mux.Handle("GET /{$}", http.RedirectHandler("/caller/", http.StatusFound))
	mux.Handle("GET /static/", static("static"))

	c, t := s.caller.wrap, s.trader.wrap
	mux.Handle("GET /caller/", c(static("caller")))
	mux.Handle("GET /caller/ws", c(s.handleWS(true)))
	mux.Handle("POST /caller/ev", c(http.HandlerFunc(s.handlePost)))
	mux.Handle("GET /caller/hist", c(http.HandlerFunc(s.handleHist)))
	mux.Handle("GET /caller/schedule", c(http.HandlerFunc(s.handleSchedule)))
	mux.Handle("GET /trader/", t(static("trader")))
	mux.Handle("GET /trader/schedule", t(http.HandlerFunc(s.handleSchedule)))
	mux.Handle("GET /trader/ws", t(s.handleWS(false)))
	mux.Handle("GET /trader/logs/{$}", t(http.HandlerFunc(s.handleLogList)))
	mux.Handle("GET /trader/logs/{file}", t(http.HandlerFunc(s.handleLogFile)))
	return mux
}

// ---------------------------------------------------------------- main

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	port, dataDir := env("PORT", "8080"), env("DATA_DIR", "./data")
	for _, k := range []string{"CALLER_PASS", "TRADER_PASS"} {
		if os.Getenv(k) == "" {
			log.Fatalf("%s is required", k)
		}
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		log.Fatalf("data dir: %v", err)
	}
	s := newServer(dataDir,
		newRole("caller", env("CALLER_USER", "caller"), os.Getenv("CALLER_PASS")),
		newRole("trader", env("TRADER_USER", "trader"), os.Getenv("TRADER_PASS")))
	s.ubiq.user, s.ubiq.pass = os.Getenv("UBIQ_API_USERNAME"), os.Getenv("UBIQ_API_PASSWORD")
	if s.ubiq.user == "" || s.ubiq.pass == "" {
		s.ubiq.user = ""
		log.Print("UBIQ_API_USERNAME / UBIQ_API_PASSWORD not set: the schedule pages will only offer the demo game, and the live safety feed is off")
	} else {
		safety = newSafetyFeed(env("LIVE_SAFETY_URL", defaultLiveSafetyURL), s.ubiq.user, s.ubiq.pass)
		log.Printf("live safety feed: %s", safety.url)
		switch v := env("KEEPALIVE_INTERVAL", defaultKeepAliveEvery.String()); v {
		case "0", "off":
			log.Print("live safety keep-alive: off (KEEPALIVE_INTERVAL)")
		default:
			d, err := time.ParseDuration(v)
			if err != nil || d < time.Second {
				log.Fatalf("KEEPALIVE_INTERVAL %q: want a duration of at least 1s (e.g. 10s), or 0 / off", v)
			}
			safety.keepAliveEvery = d
			log.Printf("live safety keep-alive: %s every %v while a caller is connected", safety.keepAliveURL, d)
		}
	}
	srv := &http.Server{Addr: ":" + port, Handler: s.routes(), ReadHeaderTimeout: 10 * time.Second}

	stopped := make(chan struct{})
	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
		<-sig
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		srv.Shutdown(ctx) // every event is already fsynced; open WebSockets just drop
		close(stopped)
	}()

	log.Printf("nhl-caller listening on :%s, data dir %s", port, dataDir)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	<-stopped
	log.Print("stopped")
}
