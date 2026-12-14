package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// fakeUbiqEvent builds one Ubiq /event entry (participants home first, so the code must sort them by priority).
func fakeUbiqEvent(id int64, competition string, start time.Time, state, away, home string, rotation int64) map[string]any {
	return map[string]any{
		"id": id, "competition": map[string]any{"name": competition}, "state": state, "rotationNumber": rotation,
		"startTime":    start.UTC().Format("2006-01-02T15:04:05.0000000Z"),
		"participants": []map[string]any{{"priority": 2, "shortName": home}, {"priority": 1, "shortName": away}},
	}
}

func TestScheduleForDay(t *testing.T) {
	at := func(s string) time.Time { v, _ := time.ParseInLocation("2006-01-02 15:04", s, eastern); return v }
	var events []ubiqEvent
	b, _ := json.Marshal([]map[string]any{
		fakeUbiqEvent(3, "NHL", at("2026-12-10 21:07"), "PENDING", "NAS", "VAN", 43),
		fakeUbiqEvent(1, "NHL", at("2026-12-10 19:07"), "PENDING", "VGK", "OTT", 29),
		fakeUbiqEvent(2, "NHL", at("2026-12-10 19:07"), "PENDING", "ANA", "MTL", 27),
		fakeUbiqEvent(4, "NHL", at("2026-12-09 19:07"), "FINAL", "DET", "NJD", 21),   // yesterday, over
		fakeUbiqEvent(5, "NHL", at("2026-12-09 22:37"), "STARTED", "SJS", "LAK", 25), // yesterday, still on
		fakeUbiqEvent(6, "NHL", at("2026-12-11 19:07"), "PENDING", "BOS", "TAM", 33), // tomorrow
		fakeUbiqEvent(7, "American Hockey League", at("2026-12-10 19:00"), "PENDING", "Utica Comets", "Laval Rocket", 1),
		fakeUbiqEvent(8, "NHL", at("2026-12-10 19:00"), "PENDING", "Bad Name", "OTT", 9), // not a team code
	})
	if err := json.Unmarshal(b, &events); err != nil {
		t.Fatal(err)
	}
	events = append(events, ubiqEvent{ID: 9, StartTime: "garbage"})
	games := scheduleForDay(events, "2026-12-10")
	var ids []string
	for _, game := range games {
		ids = append(ids, game.ID)
	}
	if strings.Join(ids, ",") != "5,2,1,3" {
		t.Fatalf("ids %v", ids)
	}
	if game := games[1]; game.Home != "MTL" || game.Away != "ANA" || game.State != "PENDING" || game.Rotation != 27 ||
		game.StartTime != at("2026-12-10 19:07").UnixMilli() {
		t.Fatalf("game %+v", game)
	}
}

func TestScheduleEndpoint(t *testing.T) {
	ts, _, s := startServer(t)
	if r := get(t, ts, "/caller/schedule", "caller", "cpass", nil); r.StatusCode != 503 {
		t.Fatalf("Ubiq not configured: %d", r.StatusCode)
	}
	now := time.Now().In(eastern)
	var askedFor url.Values
	ubiq := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, password, ok := r.BasicAuth(); !ok || user != "uu" || password != "up" {
			w.WriteHeader(401)
			return
		}
		askedFor = r.URL.Query()
		json.NewEncoder(w).Encode([]map[string]any{fakeUbiqEvent(319527, "NHL", now, "PENDING", "VGK", "OTT", 27)})
	}))
	defer ubiq.Close()
	s.ubiq.url, s.ubiq.user, s.ubiq.password = ubiq.URL+"/event/", "uu", "up"

	if r := get(t, ts, "/caller/schedule", "", "", nil); r.StatusCode != 401 {
		t.Fatalf("no login: %d", r.StatusCode)
	}
	for _, path := range []string{"/caller/schedule", "/trader/schedule"} {
		user, password := "caller", "cpass"
		if strings.HasPrefix(path, "/trader") {
			user, password = "trader", "tpass"
		}
		r := get(t, ts, path, user, password, nil)
		var schedule struct {
			Date  string          `json:"date"`
			Games []scheduledGame `json:"games"`
		}
		if r.StatusCode != 200 || json.NewDecoder(r.Body).Decode(&schedule) != nil {
			t.Fatalf("%s: %d", path, r.StatusCode)
		}
		if schedule.Date != now.Format(time.DateOnly) || len(schedule.Games) != 1 || schedule.Games[0].ID != "319527" ||
			schedule.Games[0].Home != "OTT" || schedule.Games[0].Away != "VGK" {
			t.Fatalf("%s: %+v", path, schedule)
		}
	}
	if askedFor.Get("from") != now.AddDate(0, 0, -1).Format(time.DateOnly) ||
		askedFor.Get("to") != now.AddDate(0, 0, 2).Format(time.DateOnly) || askedFor.Get("sport") != "hockey" {
		t.Fatalf("query %v", askedFor)
	}

	s.ubiq.password = "wrong"
	if r := get(t, ts, "/caller/schedule", "caller", "cpass", nil); r.StatusCode != 502 {
		t.Fatalf("Ubiq refused: %d", r.StatusCode)
	}
}

// The JSON field names are part of the contract with the schedule pages.
func TestScheduleJSONNames(t *testing.T) {
	got := string(mustJSON(scheduledGame{ID: "1", Home: "OTT", Away: "VGK", StartTime: 5, State: "PENDING", Rotation: 27}))
	if want := `{"id":"1","home":"OTT","away":"VGK","startTime":5,"state":"PENDING","rotation":27}`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}
