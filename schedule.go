// Today's games, from Ubiq's /event API. Fetched here, not by the browser, because it needs the Ubiq credentials.
// See ARCHITECTURE.md, "Schedule".
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

const ubiqEventURL = "https://api.ubiqanalytics.com/event/"

// eastern is the time zone of the NHL's schedule day (tzdata is embedded in main.go: the runtime image has none).
var eastern = func() *time.Location {
	location, err := time.LoadLocation("America/New_York")
	if err != nil {
		panic(err)
	}
	return location
}()

// ubiqClient fetches events from Ubiq. An empty user means Ubiq is not configured.
type ubiqClient struct {
	url, user, password string
	http                *http.Client
}

// ubiqEvent is one entry of Ubiq's /event response (only the fields used here).
type ubiqEvent struct {
	ID          int64 `json:"id"`
	Competition struct {
		Name string `json:"name"`
	} `json:"competition"`
	StartTime      string `json:"startTime"` // e.g. 2026-12-11T00:07:00.0000000Z
	State          string `json:"state"`     // PENDING, STARTED, FINAL, …
	RotationNumber int64  `json:"rotationNumber"`
	Participants   []struct {
		Priority  int    `json:"priority"` // 1 = away, 2 = home ("away at home")
		ShortName string `json:"shortName"`
	} `json:"participants"`
}

// events asks Ubiq for the hockey events between two dates. Ubiq reads from / to as UTC dates and stops `to` at its midnight.
func (u ubiqClient) events(ctx context.Context, from, to time.Time) ([]ubiqEvent, error) {
	query := url.Values{"from": {from.Format(time.DateOnly)}, "to": {to.Format(time.DateOnly)}, "sport": {"hockey"}}
	req, err := http.NewRequestWithContext(ctx, "GET", u.url+"?"+query.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(u.user, u.password)
	res, err := u.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", res.StatusCode)
	}
	var events []ubiqEvent
	if err := json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&events); err != nil {
		return nil, fmt.Errorf("bad response: %w", err)
	}
	return events, nil
}

// scheduledGame is one game on the schedule page. Team codes are Ubiq's (the browser maps them to the codes the
// pages use). ID is the Ubiq event id, which is also the game id and so the log's name.
type scheduledGame struct {
	ID        string `json:"id"`
	Home      string `json:"home"`
	Away      string `json:"away"`
	StartTime int64  `json:"startTime"` // Unix ms
	State     string `json:"state"`
	Rotation  int64  `json:"rotation"`
}

// scheduleForDay keeps the NHL games that start on the Eastern date `day`, plus any still under way from an earlier
// day, ordered by start time and then rotation number.
func scheduleForDay(events []ubiqEvent, day string) []scheduledGame {
	games := []scheduledGame{}
	for _, event := range events {
		if event.Competition.Name != "NHL" || event.ID <= 0 || len(event.Participants) != 2 {
			continue
		}
		start, err := time.Parse(time.RFC3339, event.StartTime)
		if err != nil || (start.In(eastern).Format(time.DateOnly) != day && event.State != "STARTED") {
			continue
		}
		awayTeam, homeTeam := event.Participants[0], event.Participants[1]
		if awayTeam.Priority > homeTeam.Priority {
			awayTeam, homeTeam = homeTeam, awayTeam
		}
		away := strings.ToUpper(strings.TrimSpace(awayTeam.ShortName))
		home := strings.ToUpper(strings.TrimSpace(homeTeam.ShortName))
		if !validTeamCode.MatchString(home) || !validTeamCode.MatchString(away) {
			continue
		}
		games = append(games, scheduledGame{ID: strconv.FormatInt(event.ID, 10), Home: home, Away: away,
			StartTime: start.UnixMilli(), State: event.State, Rotation: event.RotationNumber})
	}
	sort.SliceStable(games, func(i, j int) bool {
		if games[i].StartTime != games[j].StartTime {
			return games[i].StartTime < games[j].StartTime
		}
		return games[i].Rotation < games[j].Rotation
	})
	return games
}

// handleSchedule serves GET /caller/schedule and /trader/schedule: {"date": "2026-12-10", "games": [...]}.
func (s *server) handleSchedule(w http.ResponseWriter, r *http.Request) {
	if s.ubiq.user == "" {
		http.Error(w, "Ubiq API not configured", http.StatusServiceUnavailable)
		return
	}
	now := time.Now().In(eastern)
	today := now.Format(time.DateOnly)
	// From yesterday (games still running past midnight) to the day after tomorrow (tonight's games, in UTC dates).
	events, err := s.ubiq.events(r.Context(), now.AddDate(0, 0, -1), now.AddDate(0, 0, 2))
	if err != nil {
		log.Printf("schedule: ubiq: %v", err)
		http.Error(w, "Ubiq: "+err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(struct {
		Date  string          `json:"date"`
		Games []scheduledGame `json:"games"`
	}{today, scheduleForDay(events, today)})
}
