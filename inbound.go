// Inbound messages: what is sent TO the caller. Today that is a `prompt` (a question about one thing in the game)
// and `prompt_withdrawn` (the sender takes a prompt back). See docs/caller-spec.md 3.1, 6.4 and 7.3.
//
// They are not caller events: they have no seq and are never undone. The server stamps each one with `afterSeq`, the
// highest caller seq in the log when it recorded the message, and every reader replays it after that event.
// The trader page sends them for now (POST /trader/prompt); later the selection service will.
//
// The server checks the shape and the size only. Whether a prompt makes sense in the game is for the rules
// (web/static/rules.js) to decide when they replay it.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxInboundBytes     = 8192 // largest prompt body accepted
	maxPromptValueBytes = 512  // largest `mine` or `theirs` value, once compacted
	maxPromptTextRunes  = 280  // longest free `text`
	maxContextBytes     = 2048 // largest `context`, as the server writes it
	maxContextPenalties = 24
	maxContextNoteRunes = 140
	maxSeenIDs          = 64
)

// What a prompt can be about. "none": nothing the caller entered (or nothing in particular).
var validAboutKinds = map[string]bool{"goal": true, "penalty": true, "period": true, "score": true, "none": true}

// A prompt's `field` names the claim. The known ones are listed in docs/caller-spec.md 6.4; any other well-formed
// name is passed on, and the caller page then shows the text and lets the caller acknowledge it.
var validPromptField = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// promptAbout says what a prompt concerns. Seq is the caller event that entered it (a goal or a penalty call) and
// Ref the record it made (a penalty id). Both are missing for something the caller never entered.
type promptAbout struct {
	Kind string `json:"kind"`
	Seq  int64  `json:"seq,omitempty"`
	Ref  string `json:"ref,omitempty"`
}

// promptContext is the SENDER's view of the game when it made the prompt. Every part is optional. It may differ
// from what the caller has: the caller page shows it as context and says what has changed since.
type promptContext struct {
	AtSeq     int64             `json:"atSeq,omitempty"`     // the caller seq the sender had seen, if it follows the caller
	Period    string            `json:"period,omitempty"`    // P1 | P2 | P3 | OT | SHOOTOUT
	Score     *contextScore     `json:"score,omitempty"`     //
	Penalties *[]contextPenalty `json:"penalties,omitempty"` // penalties still open in the sender's view; [] = none
	Subject   *contextSubject   `json:"subject,omitempty"`   // which of several similar records the prompt means
	Note      string            `json:"note,omitempty"`      // anything else, one short line
}

type contextScore struct {
	Home int `json:"home"`
	Away int `json:"away"`
}

type contextPenalty struct {
	Team    string `json:"team"`
	Delayed bool   `json:"delayed,omitempty"` // the arm is up
	Outcome string `json:"outcome,omitempty"` // its length, where known
	Ref     string `json:"ref,omitempty"`
}

// contextSubject: "the 2nd of 2 penalties" (counted over the sender's list, oldest first).
type contextSubject struct {
	Kind    string `json:"kind"` // goal | penalty
	Team    string `json:"team,omitempty"`
	Ordinal int    `json:"ordinal"`
	Of      int    `json:"of,omitempty"`
}

// Prompt is one question for the caller. The field order here is the order in the log.
type Prompt struct {
	ID      string          `json:"id"`
	About   promptAbout     `json:"about"`
	Field   string          `json:"field"`
	Theirs  json.RawMessage `json:"theirs,omitempty"` // the value the sender believes
	Mine    json.RawMessage `json:"mine,omitempty"`   // what the sender thinks the caller has
	Text    string          `json:"text,omitempty"`
	Context *promptContext  `json:"context,omitempty"`
}

// Inbound is one inbound message as logged: {"inbound": {...}}.
type Inbound struct {
	ID         string  `json:"id"`
	Type       string  `json:"type"` // "prompt" | "prompt_withdrawn"
	AfterSeq   int64   `json:"afterSeq"`
	From       string  `json:"from"`
	SentAt     int64   `json:"sentAt,omitempty"`
	ReceivedAt int64   `json:"receivedAt"`
	Prompt     *Prompt `json:"prompt,omitempty"`
	PromptRef  string  `json:"promptRef,omitempty"`
}

// incomingInbound is an inbound message as a sender posts it.
type incomingInbound struct {
	ID        string          `json:"id"`
	Type      string          `json:"type"`
	SentAt    int64           `json:"sentAt"`
	Prompt    *incomingPrompt `json:"prompt"`
	PromptRef string          `json:"promptRef"`
}

type incomingPrompt struct {
	About   *promptAbout    `json:"about"`
	Field   string          `json:"field"`
	Theirs  json.RawMessage `json:"theirs"`
	Mine    json.RawMessage `json:"mine"`
	Text    string          `json:"text"`
	Context *promptContext  `json:"context"`
}

// parseInbound reads and checks one inbound message. `from` is set by the route, never by the body.
// AfterSeq, ReceivedAt and a missing id are filled in when it is recorded (game.addInbound).
func parseInbound(body []byte, from string) (Inbound, error) {
	if !utf8.Valid(body) {
		return Inbound{}, errors.New("not valid UTF-8")
	}
	var in incomingInbound
	if err := json.Unmarshal(body, &in); err != nil {
		return Inbound{}, fmt.Errorf("not a JSON message: %w", err)
	}
	if in.ID != "" && !validRef.MatchString(in.ID) {
		return Inbound{}, fmt.Errorf("id %q is not a valid id", in.ID)
	}
	if in.SentAt < 0 {
		return Inbound{}, errors.New("sentAt must not be negative")
	}
	message := Inbound{ID: in.ID, Type: in.Type, From: from, SentAt: in.SentAt}
	switch in.Type {
	case "prompt":
		if in.Prompt == nil || in.PromptRef != "" {
			return Inbound{}, errors.New("a prompt needs `prompt` and no `promptRef`")
		}
		prompt, err := checkPrompt(in.Prompt)
		if err != nil {
			return Inbound{}, err
		}
		message.Prompt = &prompt
	case "prompt_withdrawn":
		if in.Prompt != nil || !validRef.MatchString(in.PromptRef) {
			return Inbound{}, errors.New("prompt_withdrawn needs a valid `promptRef` and no `prompt`")
		}
		message.PromptRef = in.PromptRef
	default:
		return Inbound{}, fmt.Errorf("unknown inbound type %q", in.Type)
	}
	return message, nil
}

func checkPrompt(in *incomingPrompt) (Prompt, error) {
	prompt := Prompt{About: promptAbout{Kind: "none"}, Field: in.Field, Context: in.Context}
	if !validPromptField.MatchString(in.Field) {
		return Prompt{}, fmt.Errorf("field %q is not a valid field name", in.Field)
	}
	if in.About != nil {
		prompt.About = *in.About
	}
	about := prompt.About
	if !validAboutKinds[about.Kind] {
		return Prompt{}, fmt.Errorf("about.kind %q: want goal, penalty, period, score or none", about.Kind)
	}
	if about.Seq < 0 || (about.Ref != "" && !validRef.MatchString(about.Ref)) {
		return Prompt{}, errors.New("about.seq / about.ref is not valid")
	}
	var err error
	if prompt.Theirs, err = compactValue("theirs", in.Theirs); err != nil {
		return Prompt{}, err
	}
	if prompt.Mine, err = compactValue("mine", in.Mine); err != nil {
		return Prompt{}, err
	}
	if prompt.Text, err = plainText("text", in.Text, maxPromptTextRunes); err != nil {
		return Prompt{}, err
	}
	if prompt.Theirs == nil && prompt.Text == "" && about.Seq == 0 && about.Ref == "" {
		return Prompt{}, errors.New("a prompt needs `theirs`, `text` or a record it is about")
	}
	if err := checkContext(prompt.Context); err != nil {
		return Prompt{}, err
	}
	return prompt, nil
}

// compactValue checks a `mine` / `theirs` value: any JSON, small. A missing value or null comes back as nil.
func compactValue(name string, value json.RawMessage) (json.RawMessage, error) {
	if len(value) == 0 || string(value) == "null" {
		return nil, nil
	}
	compact, err := json.Marshal(value) // Marshal compacts a RawMessage (and escapes <, > and & in it)
	if err != nil {
		return nil, fmt.Errorf("%s is not valid JSON", name)
	}
	if len(compact) > maxPromptValueBytes {
		return nil, fmt.Errorf("%s is %d bytes, at most %d allowed", name, len(compact), maxPromptValueBytes)
	}
	return compact, nil
}

// plainText trims a free text and refuses one that is too long or holds control characters.
func plainText(name, text string, maxRunes int) (string, error) {
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) > maxRunes {
		return "", fmt.Errorf("%s is longer than %d characters", name, maxRunes)
	}
	for _, r := range text {
		if unicode.IsControl(r) {
			return "", fmt.Errorf("%s must not hold control characters", name)
		}
	}
	return text, nil
}

func checkContext(context *promptContext) error {
	if context == nil {
		return nil
	}
	if context.AtSeq < 0 {
		return errors.New("context.atSeq must not be negative")
	}
	if context.Period != "" && !validPeriods[context.Period] {
		return fmt.Errorf("context.period %q is not a period", context.Period)
	}
	if score := context.Score; score != nil && (score.Home < 0 || score.Home > 99 || score.Away < 0 || score.Away > 99) {
		return errors.New("context.score must be 0 to 99 for each team")
	}
	if context.Penalties != nil {
		if len(*context.Penalties) > maxContextPenalties {
			return fmt.Errorf("context.penalties holds more than %d", maxContextPenalties)
		}
		for _, penalty := range *context.Penalties {
			if !validTeams[penalty.Team] || (penalty.Outcome != "" && !validOutcomes[penalty.Outcome]) ||
				(penalty.Ref != "" && !validRef.MatchString(penalty.Ref)) {
				return errors.New("context.penalties: each needs team home or away, and a known outcome and valid ref if any")
			}
		}
	}
	if subject := context.Subject; subject != nil {
		if (subject.Kind != "goal" && subject.Kind != "penalty") || (subject.Team != "" && !validTeams[subject.Team]) ||
			subject.Ordinal < 1 || subject.Ordinal > 99 || subject.Of < 0 || subject.Of > 99 {
			return errors.New("context.subject: want kind goal or penalty, ordinal 1 to 99, and team home or away if any")
		}
	}
	var err error
	if context.Note, err = plainText("context.note", context.Note, maxContextNoteRunes); err != nil {
		return err
	}
	if size := len(mustJSON(context)); size > maxContextBytes {
		return fmt.Errorf("context is %d bytes, at most %d allowed", size, maxContextBytes)
	}
	return nil
}

// ---------------------------------------------------------------- log lines and messages

// inboundLine is an inbound message's log line. seenLine records that the caller's phone has shown a prompt.
type inboundLine struct {
	Inbound json.RawMessage `json:"inbound"`
}

type seenRecord struct {
	ID string `json:"id"`
	At int64  `json:"at"`
}

type seenLine struct {
	Seen seenRecord `json:"seen"`
}

func inboundMessage(inbound []byte) []byte {
	return mustJSON(struct {
		Type    string          `json:"type"`
		Inbound json.RawMessage `json:"inbound"`
	}{"inbound", inbound})
}

func inboundSeenMessage(seen seenRecord) []byte {
	return mustJSON(struct {
		Type string `json:"type"`
		ID   string `json:"id"`
		At   int64  `json:"at"`
	}{"inbound_seen", seen.ID, seen.At})
}

// ---------------------------------------------------------------- recording

// loggedInbound is one inbound message kept in memory to send with the history.
type loggedInbound struct {
	id       string
	isPrompt bool
	line     []byte // the message itself (the value of "inbound" in its log line)
}

func (g *game) findInbound(id string) *loggedInbound {
	for i := range g.inbound {
		if g.inbound[i].id == id {
			return &g.inbound[i]
		}
	}
	return nil
}

// addInbound records an inbound message and sends it to the caller and the traders. A message whose id is already
// in the log is dropped: the one logged is returned, with duplicate = true. It never changes the safety state and
// sends nothing to Ubiq.
func (g *game) addInbound(message Inbound) (recorded []byte, duplicate bool, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if message.ID == "" {
		for n := len(g.inbound) + 1; ; n++ {
			if message.ID = fmt.Sprintf("t%d", n); g.findInbound(message.ID) == nil {
				break
			}
		}
	} else if existing := g.findInbound(message.ID); existing != nil {
		return existing.line, true, nil
	}
	if message.Prompt != nil {
		message.Prompt.ID = message.ID
	}
	message.AfterSeq = g.lastSeq
	message.ReceivedAt = nowMillis()
	line := mustJSON(message)
	if _, err := g.logFile.Write(append(mustJSON(inboundLine{line}), '\n')); err != nil {
		return nil, false, err
	}
	if err := g.logFile.Sync(); err != nil {
		return nil, false, err
	}
	g.inbound = append(g.inbound, loggedInbound{id: message.ID, isPrompt: message.Prompt != nil, line: line})
	out := inboundMessage(line)
	for caller := range g.callers {
		caller.queue(out)
	}
	g.sendToTraders(out)
	return line, false, nil
}

// markSeen records that the caller's phone has shown these prompts (once each) and tells the traders.
// Ids that are not prompts of this game are ignored.
func (g *game) markSeen(ids []string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	wrote := false
	for _, id := range ids {
		if _, already := g.seen[id]; already {
			continue
		}
		if logged := g.findInbound(id); logged == nil || !logged.isPrompt {
			continue
		}
		seen := seenRecord{ID: id, At: nowMillis()}
		if _, err := g.logFile.Write(append(mustJSON(seenLine{seen}), '\n')); err != nil {
			return err
		}
		wrote = true
		g.seen[id] = seen.At
		g.sendToTraders(inboundSeenMessage(seen))
	}
	if wrote {
		return g.logFile.Sync()
	}
	return nil
}

// seenReport is what a caller sends when its phone has shown prompts: {"type": "inbound_seen", "ids": [...]},
// on the WebSocket or as the body of POST /caller/seen.
type seenReport struct {
	Type string   `json:"type"`
	IDs  []string `json:"ids"`
}

func parseSeenReport(body []byte) (ids []string, ok bool) {
	var report seenReport
	if json.Unmarshal(body, &report) != nil || report.Type != "inbound_seen" || len(report.IDs) > maxSeenIDs {
		return nil, false
	}
	return report.IDs, true
}

// ---------------------------------------------------------------- routes

// handleInboundPost serves POST /trader/prompt and POST /pss/prompt: a trader or the price selection service
// (`from`) sends a prompt to the caller, or withdraws one.
// 200 with the recorded message (also for a repeat of an id already logged); 400 when the shape is wrong.
func (s *server) handleInboundPost(from string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, home, away, ok := gameParams(w, r)
		if !ok {
			return
		}
		// Another site's page cannot send this content type without the browser asking first, so a prompt can only
		// come from our own trader page (or a script holding the trader login).
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			http.Error(w, "Content-Type must be application/json", http.StatusUnsupportedMediaType)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxInboundBytes))
		if err != nil {
			http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
			return
		}
		message, err := parseInbound(body, from)
		if err != nil {
			http.Error(w, "bad prompt: "+err.Error(), http.StatusBadRequest)
			return
		}
		g, err := s.joinGame(id, home, away, nil, false, 0)
		if err != nil {
			log.Printf("game %s: load: %v", id, err)
			http.Error(w, "log unavailable", http.StatusInternalServerError)
			return
		}
		defer s.leaveGame(g, nil, false)
		recorded, _, err := g.addInbound(message)
		if err != nil {
			log.Printf("game %s: write: %v", id, err)
			http.Error(w, "log write failed", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(recorded)
	})
}

// handleSeenPost serves POST /caller/seen: the HTTP copy of the caller's inbound_seen report.
func (s *server) handleSeenPost(w http.ResponseWriter, r *http.Request) {
	id, home, away, ok := gameParams(w, r)
	if !ok {
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxInboundBytes))
	if err != nil {
		http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
		return
	}
	ids, ok := parseSeenReport(body)
	if !ok {
		http.Error(w, "bad report", http.StatusBadRequest)
		return
	}
	g, err := s.joinGame(id, home, away, nil, false, 0)
	if err != nil {
		log.Printf("game %s: load: %v", id, err)
		http.Error(w, "log unavailable", http.StatusInternalServerError)
		return
	}
	defer s.leaveGame(g, nil, false)
	if err := g.markSeen(ids); err != nil {
		log.Printf("game %s: write: %v", id, err)
		http.Error(w, "log write failed", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
