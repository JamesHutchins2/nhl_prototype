// Command convert_logs turns game logs written in the old short-code format into the readable format described in
// ARCHITECTURE.md, so they can be read by people and loaded by the current server.
//
//	go run ./scripts/convert_logs <old_logs_dir> <new_logs_dir>
//
// Every *.jsonl in the old folder is converted into a file of the same name in the new folder. The old files are only
// read, never changed, and an existing file in the new folder is never overwritten. A line that is not in the old
// format (blank, cut off by a crash, or already converted) is copied unchanged and counted in the summary.
//
// Old format, for reference:
//
//	{"meta":{"g":"401937079","h":"ATL","a":"BOS"},"r":1765213456000}
//	{"s":42,"e":"GH","t":1765213456123,"r":1765213456178,"z":",D,2,3,1,,0,0,,,0"}
//
// where e is an event code (GH = goal home) and z is the game state after the event, either the positional string
// "p,d,q,h,a,k,sh,sa,f,dp,rv,pl,gp" or, in the oldest lines, a JSON object with those letters as keys.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: convert_logs <old_logs_dir> <new_logs_dir>")
		os.Exit(2)
	}
	if err := convertFolder(os.Args[1], os.Args[2], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "convert_logs:", err)
		os.Exit(1)
	}
}

// convertFolder converts every *.jsonl in inDir into outDir and prints one summary line per file.
func convertFolder(inDir, outDir string, summary io.Writer) error {
	if sameFolder(inDir, outDir) {
		return errors.New("the new folder must not be the old folder: old logs are never overwritten")
	}
	paths, err := filepath.Glob(filepath.Join(inDir, "*.jsonl"))
	if err != nil {
		return err
	}
	if len(paths) == 0 {
		return fmt.Errorf("no .jsonl files in %s", inDir)
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	sort.Strings(paths)
	failed := 0
	for _, inPath := range paths {
		outPath := filepath.Join(outDir, filepath.Base(inPath))
		counts, err := convertFile(inPath, outPath)
		if err != nil {
			fmt.Fprintf(summary, "%s: NOT CONVERTED: %v\n", filepath.Base(inPath), err)
			failed++
			continue
		}
		fmt.Fprintf(summary, "%s: %d events converted, %d game line(s), %d line(s) copied unchanged\n",
			filepath.Base(inPath), counts.events, counts.gameLines, counts.copied)
	}
	if failed > 0 {
		return fmt.Errorf("%d file(s) not converted", failed)
	}
	return nil
}

// sameFolder reports whether two paths name the same folder (following symlinks when both exist).
func sameFolder(a, b string) bool {
	absA, errA := filepath.Abs(a)
	absB, errB := filepath.Abs(b)
	if errA != nil || errB != nil {
		return false
	}
	if absA == absB {
		return true
	}
	infoA, errA := os.Stat(absA)
	infoB, errB := os.Stat(absB)
	return errA == nil && errB == nil && os.SameFile(infoA, infoB)
}

type lineCounts struct{ events, gameLines, copied int }

func convertFile(inPath, outPath string) (lineCounts, error) {
	in, err := os.Open(inPath)
	if err != nil {
		return lineCounts{}, err
	}
	defer in.Close()
	// O_EXCL: never overwrite a file that is already in the new folder.
	out, err := os.OpenFile(outPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return lineCounts{}, err
	}
	counts, err := convertLog(in, out)
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	return counts, err
}

// convertLog converts one log, line by line.
func convertLog(in io.Reader, out io.Writer) (lineCounts, error) {
	var counts lineCounts
	var standing []oldEvent // the events not undone so far, oldest first (for leftTeamInFirstPeriod)
	reader := bufio.NewReader(in)
	writer := bufio.NewWriter(out)
	for {
		line, readErr := reader.ReadBytes('\n')
		if readErr != nil && readErr != io.EOF {
			return counts, readErr
		}
		hadNewline := bytes.HasSuffix(line, []byte("\n"))
		line = bytes.TrimSuffix(line, []byte("\n"))
		if len(line) > 0 || hadNewline {
			converted, kind := convertLine(line, &standing)
			switch kind {
			case eventLine:
				counts.events++
			case gameLine:
				counts.gameLines++
			default:
				counts.copied++
			}
			writer.Write(converted)
			if hadNewline {
				writer.WriteByte('\n')
			}
		}
		if readErr == io.EOF {
			break
		}
	}
	return counts, writer.Flush()
}

type lineKind int

const (
	copiedLine lineKind = iota
	gameLine
	eventLine
)

// oldLine is any line of an old log: the meta line or an event line.
type oldLine struct {
	Meta *struct {
		G string `json:"g"`
		H string `json:"h"`
		A string `json:"a"`
	} `json:"meta"`
	R int64           `json:"r"`
	S int64           `json:"s"`
	E string          `json:"e"`
	T int64           `json:"t"`
	X *int64          `json:"x"`
	Z json.RawMessage `json:"z"`
}

type oldEvent struct {
	seq  int64
	code string
}

// convertLine converts one line. standing is updated with the event, so later lines know which events are undone.
func convertLine(line []byte, standing *[]oldEvent) ([]byte, lineKind) {
	var old oldLine
	if json.Unmarshal(line, &old) != nil {
		return line, copiedLine
	}
	if old.Meta != nil {
		return mustJSON(newGameLine{
			Game:      newGameInfo{ID: old.Meta.G, Home: old.Meta.H, Away: old.Meta.A},
			CreatedAt: old.R,
		}), gameLine
	}
	fields, known := codeTable[old.E]
	if old.S <= 0 || !known || (old.E == "U") != (old.X != nil) {
		return line, copiedLine
	}
	oldState, ok := parseOldState(old.Z)
	if !ok {
		return line, copiedLine
	}

	// Replay undo the way the old reducer did: an undo removes the newest standing event.
	if old.E == "U" {
		if len(*standing) > 0 {
			*standing = (*standing)[:len(*standing)-1]
		}
	} else {
		*standing = append(*standing, oldEvent{seq: old.S, code: old.E})
	}

	event := fields
	event.Seq, event.TappedAt, event.ReceivedAt = old.S, old.T, old.R
	if old.E == "U" {
		event.Undoes = *old.X
	}
	state := oldState.toNewState()
	state.LeftTeamInFirstPeriod = leftTeamOf(*standing)
	event.State = state
	return mustJSON(event), eventLine
}

// leftTeamOf is the team the latest standing sides event put on the left, or nil when there is none.
func leftTeamOf(standing []oldEvent) *string {
	for i := len(standing) - 1; i >= 0; i-- {
		switch standing[i].code {
		case "LA":
			return text("away")
		case "LH":
			return text("home")
		}
	}
	return nil
}

// codeTable gives, for every old event code, the new event's type and extra fields.
var codeTable = map[string]newEvent{
	"LA":   {Type: "sides_confirmed", LeftTeam: "away"},
	"LH":   {Type: "sides_confirmed", LeftTeam: "home"},
	"Q1":   {Type: "period_changed", Period: "P1"},
	"Q2":   {Type: "period_changed", Period: "P2"},
	"Q3":   {Type: "period_changed", Period: "P3"},
	"Q4":   {Type: "period_changed", Period: "OT"},
	"Q5":   {Type: "period_changed", Period: "SHOOTOUT"},
	"D1":   {Type: "danger"},
	"D0":   {Type: "safe"},
	"H":    {Type: "possession", Team: "home"},
	"A":    {Type: "possession", Team: "away"},
	"DPH1": {Type: "delayed_penalty_on", Team: "home"},
	"DPA1": {Type: "delayed_penalty_on", Team: "away"},
	"DPH0": {Type: "delayed_penalty_off", Team: "home"},
	"DPA0": {Type: "delayed_penalty_off", Team: "away"},
	"DPH2": {Type: "delayed_penalty_off", Team: "home", Minutes: 2},
	"DPA2": {Type: "delayed_penalty_off", Team: "away", Minutes: 2},
	"DPH4": {Type: "delayed_penalty_off", Team: "home", Minutes: 4},
	"DPA4": {Type: "delayed_penalty_off", Team: "away", Minutes: 4},
	"DPH5": {Type: "delayed_penalty_off", Team: "home", Minutes: 5},
	"DPA5": {Type: "delayed_penalty_off", Team: "away", Minutes: 5},
	"GH":   {Type: "goal", Team: "home"},
	"GA":   {Type: "goal", Team: "away"},
	"RV1":  {Type: "review_on"},
	"RV0":  {Type: "review_off"},
	"PL1":  {Type: "puck_live"},
	"PL0":  {Type: "puck_dead"},
	"GPH1": {Type: "goalie_pulled", Team: "home"},
	"GPA1": {Type: "goalie_pulled", Team: "away"},
	"GPH0": {Type: "goalie_back", Team: "home"},
	"GPA0": {Type: "goalie_back", Team: "away"},
	"SH":   {Type: "shootout_shooter", Team: "home"},
	"SA":   {Type: "shootout_shooter", Team: "away"},
	"SS":   {Type: "shootout_shot_started"},
	"SY":   {Type: "shootout_goal"},
	"SN":   {Type: "shootout_miss"},
	"U":    {Type: "undo"},
}

// ---------------------------------------------------------------- the old state snapshot `z`

// oldState holds the letters of the old z: p possession, d danger state, q period number, h / a score, k shooter,
// sh / sa shootout goals, f shot in progress, dp delayed penalties, rv review, pl puck live, gp goalies pulled.
type oldState struct {
	p, d   string
	q      int
	h, a   int
	k      string
	sh, sa int
	f      string
	dp     string
	rv, pl int
	gp     string
}

// parseOldState reads z in either old form. ok is false when it can't be read or the period is unknown.
func parseOldState(z json.RawMessage) (oldState, bool) {
	var positional string
	if json.Unmarshal(z, &positional) == nil {
		return parsePositionalState(positional)
	}
	var object map[string]any
	if json.Unmarshal(z, &object) != nil || object == nil {
		return oldState{}, false
	}
	state := oldState{
		p: textValue(object["p"]), d: textValue(object["d"]), q: numberValue(object["q"]),
		h: numberValue(object["h"]), a: numberValue(object["a"]), k: textValue(object["k"]),
		sh: numberValue(object["sh"]), sa: numberValue(object["sa"]), f: textValue(object["f"]),
		dp: textValue(object["dp"]), rv: numberValue(object["rv"]), pl: numberValue(object["pl"]), gp: textValue(object["gp"]),
	}
	if _, hasPeriod := object["q"]; !hasPeriod {
		state.q = 1 // the oldest lines had no periods yet
	}
	return state, state.q >= 1 && state.q <= 5
}

func parsePositionalState(z string) (oldState, bool) {
	v := strings.Split(z, ",")
	for len(v) < 13 { // older lines end before pl / gp
		v = append(v, "")
	}
	number := func(s string) int { n, _ := strconv.Atoi(s); return n }
	q, err := strconv.Atoi(v[2])
	if err != nil || q < 1 || q > 5 {
		return oldState{}, false
	}
	return oldState{p: v[0], d: v[1], q: q, h: number(v[3]), a: number(v[4]), k: v[5], sh: number(v[6]), sa: number(v[7]),
		f: v[8], dp: v[9], rv: number(v[10]), pl: number(v[11]), gp: v[12]}, true
}

func textValue(v any) string {
	s, _ := v.(string)
	return s
}

func numberValue(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case string:
		i, _ := strconv.Atoi(n)
		return i
	}
	return 0
}

var periodNames = map[int]string{1: "P1", 2: "P2", 3: "P3", 4: "OT", 5: "SHOOTOUT"}

func (old oldState) toNewState() newState {
	return newState{
		Period:          periodNames[old.q],
		Safety:          map[string]*string{"D": text("danger"), "S": text("safe")}[old.d],
		Score:           teamCounts{Home: old.h, Away: old.a},
		Possession:      teamOf(old.p),
		DelayedPenalty:  teamFlags{Home: strings.Contains(old.dp, "H"), Away: strings.Contains(old.dp, "A")},
		PotentialReview: old.rv == 1,
		PuckLive:        old.pl == 1,
		GoaliePulled:    teamFlags{Home: strings.Contains(old.gp, "H"), Away: strings.Contains(old.gp, "A")},
		Shootout: shootoutState{
			Shooter:        teamOf(old.k),
			ShotInProgress: old.f == "S",
			Goals:          teamCounts{Home: old.sh, Away: old.sa},
		},
	}
}

// teamOf turns an old team letter into "home" / "away", or nil for none.
func teamOf(letter string) *string {
	switch letter {
	case "H":
		return text("home")
	case "A":
		return text("away")
	}
	return nil
}

func text(s string) *string { return &s }

// ---------------------------------------------------------------- the new format (as in protocol.go)

type newGameLine struct {
	Game      newGameInfo `json:"game"`
	CreatedAt int64       `json:"createdAt"`
}

type newGameInfo struct {
	ID   string `json:"id"`
	Home string `json:"home"`
	Away string `json:"away"`
}

type newEvent struct {
	Seq        int64    `json:"seq"`
	Type       string   `json:"type"`
	Team       string   `json:"team,omitempty"`
	Period     string   `json:"period,omitempty"`
	Minutes    int      `json:"minutes,omitempty"`
	LeftTeam   string   `json:"leftTeam,omitempty"`
	Undoes     int64    `json:"undoes,omitempty"`
	TappedAt   int64    `json:"tappedAt"`
	ReceivedAt int64    `json:"receivedAt,omitempty"`
	State      newState `json:"state"`
}

type newState struct {
	Period                string        `json:"period"`
	Safety                *string       `json:"safety"`
	Score                 teamCounts    `json:"score"`
	Possession            *string       `json:"possession"`
	DelayedPenalty        teamFlags     `json:"delayedPenalty"`
	PotentialReview       bool          `json:"potentialReview"`
	PuckLive              bool          `json:"puckLive"`
	GoaliePulled          teamFlags     `json:"goaliePulled"`
	Shootout              shootoutState `json:"shootout"`
	LeftTeamInFirstPeriod *string       `json:"leftTeamInFirstPeriod"`
}

type teamCounts struct {
	Home int `json:"home"`
	Away int `json:"away"`
}

type teamFlags struct {
	Home bool `json:"home"`
	Away bool `json:"away"`
}

type shootoutState struct {
	Shooter        *string    `json:"shooter"`
	ShotInProgress bool       `json:"shotInProgress"`
	Goals          teamCounts `json:"goals"`
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
