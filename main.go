// NHL Caller server: a durable relay between the caller's phone and the traders' browsers. See ARCHITECTURE.md.
//
// It logs in each user, checks each caller event, drops duplicates by seq, appends the event to the game's log file,
// fsyncs, passes it on to traders and acknowledges it. Game rules live in the browser (web/static/rules.js), not here.
//
// This file: configuration, startup and the list of routes.
package main

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata" // the runtime image has no time zone files
)

//go:embed web
var webFiles embed.FS

func nowMillis() int64 { return time.Now().UnixMilli() }

// server holds everything the handlers share.
type server struct {
	dataDir        string
	caller, trader account
	pss            *account   // the price selection service (nhl_pss): reads the logs, posts prompts; nil = off
	replays        *replayHub // recorded games played again (replay.go); nil = off
	ubiq           ubiqClient // schedule source; an empty user means not configured

	mu    sync.Mutex // guards games. Lock order: server.mu, then game.mu
	games map[string]*game
}

func newServer(dataDir string, caller, trader account) *server {
	return &server{dataDir: dataDir, caller: caller, trader: trader, games: map[string]*game{},
		ubiq: ubiqClient{url: ubiqEventURL, http: &http.Client{Timeout: 10 * time.Second}}}
}

// staticFiles serves one folder of web/, revalidated on every request (Cache-Control: no-cache).
func staticFiles(folder string) http.Handler {
	sub, err := fs.Sub(webFiles, "web/"+folder)
	if err != nil {
		panic(err)
	}
	files := http.StripPrefix("/"+folder, http.FileServer(http.FS(sub)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		files.ServeHTTP(w, r)
	})
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") })
	mux.Handle("GET /{$}", http.RedirectHandler("/caller/", http.StatusFound))
	mux.Handle("GET /static/", staticFiles("static"))

	callerOnly, traderOnly := s.caller.requireLogin, s.trader.requireLogin
	mux.Handle("GET /caller/", callerOnly(staticFiles("caller")))
	mux.Handle("GET /caller/ws", callerOnly(s.handleWebSocket(true)))
	mux.Handle("POST /caller/event", callerOnly(http.HandlerFunc(s.handleEventPost)))
	mux.Handle("GET /caller/history", callerOnly(http.HandlerFunc(s.handleHistory)))
	mux.Handle("POST /caller/seen", callerOnly(http.HandlerFunc(s.handleSeenPost)))
	mux.Handle("GET /caller/schedule", callerOnly(http.HandlerFunc(s.handleSchedule)))
	mux.Handle("GET /trader/", traderOnly(staticFiles("trader")))
	mux.Handle("GET /trader/schedule", traderOnly(http.HandlerFunc(s.handleSchedule)))
	mux.Handle("GET /trader/ws", traderOnly(s.handleWebSocket(false)))
	mux.Handle("POST /trader/prompt", traderOnly(s.handleInboundPost("trader")))
	mux.Handle("GET /trader/logs/{$}", traderOnly(http.HandlerFunc(s.handleLogList)))
	mux.Handle("GET /trader/logs/{file}", traderOnly(http.HandlerFunc(s.handleLogFile)))
	// The price selection service's link (until the RabbitMQ exchange of caller-spec 9 is built): it follows each
	// game on a WebSocket (handlePssWebSocket) and posts its prompts, which are recorded as from "pss". Only with
	// PSS_PASS set. /pss/logs is kept so an nhl_pss that still reads the logs works until it is redeployed.
	if s.pss != nil {
		pssOnly := s.pss.requireLogin
		mux.Handle("GET /pss/ws", pssOnly(http.HandlerFunc(s.handlePssWebSocket)))
		mux.Handle("GET /pss/logs/{$}", pssOnly(http.HandlerFunc(s.handleLogList)))
		mux.Handle("GET /pss/logs/{file}", pssOnly(http.HandlerFunc(s.handleLogFile)))
		mux.Handle("POST /pss/prompt", pssOnly(s.handleInboundPost("pss")))
	}
	// Replays (replay.go), only with REPLAY_PASS set.
	if s.replays != nil {
		mux.Handle("GET /replay/ws", s.replays.account.requireLogin(http.HandlerFunc(s.handleReplayRunner)))
		mux.Handle("GET /caller/replays", callerOnly(http.HandlerFunc(s.handleReplayList)))
		mux.Handle("POST /caller/replays", callerOnly(http.HandlerFunc(s.handleReplayCreate)))
		mux.Handle("POST /caller/replay-control", callerOnly(http.HandlerFunc(s.handleReplayControl)))
		mux.Handle("GET /trader/replays", traderOnly(http.HandlerFunc(s.handleReplayList)))
	}
	return mux
}

// envOr returns the environment variable, or fallback when it is unset or empty.
func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func main() {
	port, dataDir := envOr("PORT", "8080"), envOr("DATA_DIR", "./data")
	for _, name := range []string{"CALLER_PASS", "TRADER_PASS"} {
		if os.Getenv(name) == "" {
			log.Fatalf("%s is required", name)
		}
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		log.Fatalf("data dir: %v", err)
	}
	s := newServer(dataDir,
		newAccount("caller", envOr("CALLER_USER", "caller"), os.Getenv("CALLER_PASS")),
		newAccount("trader", envOr("TRADER_USER", "trader"), os.Getenv("TRADER_PASS")))
	if password := os.Getenv("PSS_PASS"); password != "" {
		pss := newAccount("pss", envOr("PSS_USER", "pss"), password)
		s.pss = &pss
	}
	if password := os.Getenv("REPLAY_PASS"); password != "" {
		s.replays = newReplayHub(newAccount("replay", envOr("REPLAY_USER", "replay"), password))
	}
	configureUbiq(s)

	httpServer := &http.Server{Addr: ":" + port, Handler: s.routes(), ReadHeaderTimeout: 10 * time.Second}
	stopped := make(chan struct{})
	go func() {
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
		<-signals
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		httpServer.Shutdown(ctx) // every event is already fsynced; open WebSockets just drop and reconnect later
		close(stopped)
	}()

	log.Printf("nhl-caller listening on :%s, data dir %s", port, dataDir)
	if err := httpServer.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
	<-stopped
	log.Print("stopped")
}

// configureUbiq sets up the schedule source and the live safety feed from the UBIQ_API_* variables.
//
// UBIQ_LIVE_SAFETY_ENABLED switches the live safety feed (safety events and keep-alives, POSTed to Ubiq): off unless
// set to true (1, t, true, …). While off, no feed is set up, so nothing is ever POSTed to Ubiq; the schedule (a read)
// still works with the credentials.
func configureUbiq(s *server) {
	liveSafetyEnabled, err := envBool("UBIQ_LIVE_SAFETY_ENABLED")
	if err != nil {
		log.Fatal(err)
	}
	if !liveSafetyEnabled {
		log.Print("Ubiq live safety disabled (UBIQ_LIVE_SAFETY_ENABLED is not true): no safety events or keep-alives are sent to Ubiq")
	}
	user, password := os.Getenv("UBIQ_API_USERNAME"), os.Getenv("UBIQ_API_PASSWORD")
	if user == "" || password == "" {
		log.Print("UBIQ_API_USERNAME / UBIQ_API_PASSWORD not set: the schedule pages will only offer the demo game, and the live safety feed is off")
		return
	}
	s.ubiq.user, s.ubiq.password = user, password
	if !liveSafetyEnabled {
		return
	}

	liveSafety = newSafetyFeed(envOr("LIVE_SAFETY_URL", defaultLiveSafetyURL), user, password)
	log.Printf("live safety feed: %s", liveSafety.url)
	switch value := envOr("KEEPALIVE_INTERVAL", defaultKeepAliveEvery.String()); value {
	case "0", "off":
		log.Print("live safety keep-alive: off (KEEPALIVE_INTERVAL)")
	default:
		every, err := time.ParseDuration(value)
		if err != nil || every < time.Second {
			log.Fatalf("KEEPALIVE_INTERVAL %q: want a duration of at least 1s (e.g. 10s), or 0 / off", value)
		}
		liveSafety.keepAliveEvery = every
		log.Printf("live safety keep-alive: %s every %v while a caller is connected", liveSafety.keepAliveURL, every)
	}
}

// envBool reads a true/false environment variable: unset or empty is false; otherwise it must parse as a bool
// (strconv.ParseBool).
func envBool(name string) (bool, error) {
	value := os.Getenv(name)
	if value == "" {
		return false, nil
	}
	enabled, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("%s %q: want true or false (or unset, which is false)", name, value)
	}
	return enabled, nil
}
