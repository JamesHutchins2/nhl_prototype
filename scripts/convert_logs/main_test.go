package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const oldLog = `{"meta":{"g":"401937079","h":"ATL","a":"BOS"},"r":1765213456000}
{"s":1,"e":"LH","t":1765213456100,"r":1765213456150,"z":",,1,0,0,,0,0,,,0,0,"}
{"s":2,"e":"Q2","t":1765213456110,"r":1765213456160,"z":",,2,0,0,,0,0,,,0,0,"}
{"s":3,"e":"GH","t":1765213456123,"r":1765213456178,"z":",D,2,1,0,,0,0,,,0"}
{"s":4,"e":"DPA2","t":1765213456200,"r":1765213456250,"z":",D,2,1,0,,0,0,,,1,1,HA"}
{"s":5,"e":"U","t":1765213456300,"r":1765213456350,"x":4,"z":",D,2,1,0,,0,0,,A,0,1,H"}
{"s":6,"e":"H","t":1765213456400,"r":1765213456450,"z":{"p":"H","d":"S","q":4,"h":1,"a":0,"f":""}}
{"s":7,"e":"SS","t":1765213456500,"r":1765213456550,"z":"H,S,5,1,0,A,2,1,S,,0,,"}
{"s":8,"e":"B
`

func TestConvertLog(t *testing.T) {
	var out bytes.Buffer
	counts, err := convertLog(strings.NewReader(oldLog), &out)
	if err != nil {
		t.Fatal(err)
	}
	if counts != (lineCounts{events: 7, gameLines: 1, copied: 1}) {
		t.Fatalf("counts %+v", counts)
	}
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	want := []string{
		`{"game":{"id":"401937079","home":"ATL","away":"BOS"},"createdAt":1765213456000}`,
		`{"seq":1,"type":"sides_confirmed","leftTeam":"home","tappedAt":1765213456100,"receivedAt":1765213456150,"state":{"period":"P1","safety":null,"score":{"home":0,"away":0},"possession":null,"delayedPenalty":{"home":false,"away":false},"potentialReview":false,"puckLive":false,"goaliePulled":{"home":false,"away":false},"shootout":{"shooter":null,"shotInProgress":false,"goals":{"home":0,"away":0}},"leftTeamInFirstPeriod":"home"}}`,
		`{"seq":2,"type":"period_changed","period":"P2","tappedAt":1765213456110,"receivedAt":1765213456160,"state":{"period":"P2","safety":null,"score":{"home":0,"away":0},"possession":null,"delayedPenalty":{"home":false,"away":false},"potentialReview":false,"puckLive":false,"goaliePulled":{"home":false,"away":false},"shootout":{"shooter":null,"shotInProgress":false,"goals":{"home":0,"away":0}},"leftTeamInFirstPeriod":"home"}}`,
		`{"seq":3,"type":"goal","team":"home","tappedAt":1765213456123,"receivedAt":1765213456178,"state":{"period":"P2","safety":"danger","score":{"home":1,"away":0},"possession":null,"delayedPenalty":{"home":false,"away":false},"potentialReview":false,"puckLive":false,"goaliePulled":{"home":false,"away":false},"shootout":{"shooter":null,"shotInProgress":false,"goals":{"home":0,"away":0}},"leftTeamInFirstPeriod":"home"}}`,
		`{"seq":4,"type":"delayed_penalty_off","team":"away","minutes":2,"tappedAt":1765213456200,"receivedAt":1765213456250,"state":{"period":"P2","safety":"danger","score":{"home":1,"away":0},"possession":null,"delayedPenalty":{"home":false,"away":false},"potentialReview":true,"puckLive":true,"goaliePulled":{"home":true,"away":true},"shootout":{"shooter":null,"shotInProgress":false,"goals":{"home":0,"away":0}},"leftTeamInFirstPeriod":"home"}}`,
		`{"seq":5,"type":"undo","undoes":4,"tappedAt":1765213456300,"receivedAt":1765213456350,"state":{"period":"P2","safety":"danger","score":{"home":1,"away":0},"possession":null,"delayedPenalty":{"home":false,"away":true},"potentialReview":false,"puckLive":true,"goaliePulled":{"home":true,"away":false},"shootout":{"shooter":null,"shotInProgress":false,"goals":{"home":0,"away":0}},"leftTeamInFirstPeriod":"home"}}`,
		`{"seq":6,"type":"possession","team":"home","tappedAt":1765213456400,"receivedAt":1765213456450,"state":{"period":"OT","safety":"safe","score":{"home":1,"away":0},"possession":"home","delayedPenalty":{"home":false,"away":false},"potentialReview":false,"puckLive":false,"goaliePulled":{"home":false,"away":false},"shootout":{"shooter":null,"shotInProgress":false,"goals":{"home":0,"away":0}},"leftTeamInFirstPeriod":"home"}}`,
		`{"seq":7,"type":"shootout_shot_started","tappedAt":1765213456500,"receivedAt":1765213456550,"state":{"period":"SHOOTOUT","safety":"safe","score":{"home":1,"away":0},"possession":"home","delayedPenalty":{"home":false,"away":false},"potentialReview":false,"puckLive":false,"goaliePulled":{"home":false,"away":false},"shootout":{"shooter":"away","shotInProgress":true,"goals":{"home":2,"away":1}},"leftTeamInFirstPeriod":"home"}}`,
		`{"s":8,"e":"B`, // cut off by a crash: copied as it was
	}
	if len(lines) != len(want) {
		t.Fatalf("%d lines:\n%s", len(lines), out.String())
	}
	for i := range want {
		if lines[i] != want[i] {
			t.Errorf("line %d:\n got %s\nwant %s", i+1, lines[i], want[i])
		}
	}
}

// Undoing the sides event takes leftTeamInFirstPeriod back to null.
func TestConvertLogUndoneSides(t *testing.T) {
	var out bytes.Buffer
	convertLog(strings.NewReader(`{"s":1,"e":"LA","t":1,"r":2,"z":",,1,0,0,,0,0,,,0,0,"}
{"s":2,"e":"U","t":3,"r":4,"x":1,"z":",,1,0,0,,0,0,,,0,0,"}
`), &out)
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if !strings.HasSuffix(lines[0], `"leftTeamInFirstPeriod":"away"}}`) || !strings.HasSuffix(lines[1], `"leftTeamInFirstPeriod":null}}`) {
		t.Fatalf("got:\n%s", out.String())
	}
}

func TestConvertFolder(t *testing.T) {
	inDir, outDir := t.TempDir(), filepath.Join(t.TempDir(), "new")
	os.WriteFile(filepath.Join(inDir, "401937079.jsonl"), []byte(oldLog), 0o644)
	var summary bytes.Buffer
	if err := convertFolder(inDir, outDir, &summary); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(summary.String(), "401937079.jsonl: 7 events converted, 1 game line(s), 1 line(s) copied unchanged") {
		t.Fatalf("summary: %s", summary.String())
	}
	if b, _ := os.ReadFile(filepath.Join(inDir, "401937079.jsonl")); string(b) != oldLog {
		t.Fatal("the old log was changed")
	}
	// A second run must not overwrite what is already converted.
	if err := convertFolder(inDir, outDir, &summary); err == nil {
		t.Fatal("overwrote an existing converted log")
	}
	if err := convertFolder(inDir, inDir, &summary); err == nil {
		t.Fatal("converted a folder into itself")
	}
}
