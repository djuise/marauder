package sonarr

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestCurrentSeason(t *testing.T) {
	today := time.Now().UTC().Truncate(24 * time.Hour)
	date := func(days int) string { return today.AddDate(0, 0, days).Format("2006-01-02") }
	for _, tc := range []struct {
		name     string
		episodes []Episode
		want     int
	}{
		{"current season beats announced next season", []Episode{{SeasonNumber: 2, AirDate: date(7)}, {SeasonNumber: 3, AirDate: date(90)}}, 2},
		{"next season after prior finale", []Episode{{SeasonNumber: 2, AirDate: date(-1)}, {SeasonNumber: 3, AirDate: date(90)}}, 3},
		{"finale today", []Episode{{SeasonNumber: 2, AirDate: date(0)}}, 2},
		{"fully aired", []Episode{{SeasonNumber: 2, AirDate: date(-1)}}, 0},
		{"unknown dates", []Episode{{SeasonNumber: 2}}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := currentSeason(today, tc.episodes); got != tc.want {
				t.Fatalf("currentSeason = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestPollerOnlyCreatesCurrentSeasonOfOngoingSeries(t *testing.T) {
	today := time.Now().UTC().Truncate(24 * time.Hour)
	oldURL := fakeURL
	currentURL := "https://faketracker.test/forum/viewtopic.php?t=10"
	endedURL := "https://faketracker.test/forum/viewtopic.php?t=11"
	unmappedURL := "https://faketracker.test/forum/viewtopic.php?t=12"
	records := []HistoryRecord{
		{ID: 1, Date: today.Add(time.Hour), EpisodeID: 21, SeriesID: 7, Data: HistoryData{NzbInfoURL: oldURL}},
		{ID: 2, Date: today.Add(2 * time.Hour), EpisodeID: 31, SeriesID: 7, Data: HistoryData{NzbInfoURL: currentURL}},
		{ID: 3, Date: today.Add(3 * time.Hour), EpisodeID: 41, SeriesID: 8, Data: HistoryData{NzbInfoURL: endedURL}},
		{ID: 4, Date: today.Add(4 * time.Hour), Data: HistoryData{NzbInfoURL: unmappedURL}},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/history/since":
			_ = json.NewEncoder(w).Encode(records)
		case "/api/v3/episode/21":
			_ = json.NewEncoder(w).Encode(Episode{ID: 21, SeriesID: 7, SeasonNumber: 2, EpisodeNumber: 1})
		case "/api/v3/episode/31":
			_ = json.NewEncoder(w).Encode(Episode{ID: 31, SeriesID: 7, SeasonNumber: 3, EpisodeNumber: 1})
		case "/api/v3/episode/41":
			_ = json.NewEncoder(w).Encode(Episode{ID: 41, SeriesID: 8, SeasonNumber: 1, EpisodeNumber: 1})
		case "/api/v3/series/7":
			_ = json.NewEncoder(w).Encode(Series{ID: 7, Status: "continuing"})
		case "/api/v3/series/8":
			_ = json.NewEncoder(w).Encode(Series{ID: 8, Status: "ended"})
		case "/api/v3/episode":
			_ = json.NewEncoder(w).Encode([]Episode{{SeriesID: 7, SeasonNumber: 2, AirDate: today.AddDate(0, 0, -30).Format("2006-01-02")}, {SeriesID: 7, SeasonNumber: 3, AirDate: today.AddDate(0, 0, 7).Format("2006-01-02")}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	owner := uuid.New()
	past := today.Add(-time.Hour)
	inst := baseInstance(srv.URL, owner)
	inst.LastSeenAt = &past
	store := &fakeTopics{}
	instances := &fakeInstances{}
	p := newTestPoller(instances, fakeAdmin{}, store)
	p.pollOnce(context.Background(), inst)
	if len(store.created) != 1 || store.created[0].URL != currentURL {
		t.Fatalf("created topics = %+v, want only current season", store.created)
	}
	if instances.cursors[inst.ID] == nil || !instances.cursors[inst.ID].Equal(records[3].Date) {
		t.Fatal("deliberately skipped grabs did not advance cursor")
	}
}

func TestPollerRetriesEligibilityAPIError(t *testing.T) {
	today := time.Now().UTC().Truncate(24 * time.Hour)
	var failed bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/history/since":
			_ = json.NewEncoder(w).Encode([]HistoryRecord{{ID: 1, Date: today.Add(time.Hour), EpisodeID: 31, Data: HistoryData{NzbInfoURL: fakeURL}}})
		case "/api/v3/episode/31":
			if !failed {
				failed = true
				http.Error(w, "temporary", http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode(Episode{ID: 31, SeriesID: 7, SeasonNumber: 1})
		case "/api/v3/series/7":
			_ = json.NewEncoder(w).Encode(Series{ID: 7, Status: "continuing"})
		case "/api/v3/episode":
			_ = json.NewEncoder(w).Encode([]Episode{{SeasonNumber: 1, AirDate: today.AddDate(0, 0, 7).Format("2006-01-02")}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	owner := uuid.New()
	past := today.Add(-time.Hour)
	inst := baseInstance(srv.URL, owner)
	inst.LastSeenAt = &past
	store := &fakeTopics{}
	instances := &fakeInstances{}
	p := newTestPoller(instances, fakeAdmin{}, store)
	p.pollOnce(context.Background(), inst)
	if len(store.created) != 0 || instances.cursors[inst.ID] != nil {
		t.Fatal("failed eligibility request created topic or advanced cursor")
	}
	p.pollOnce(context.Background(), inst)
	if len(store.created) != 1 || instances.cursors[inst.ID] == nil {
		t.Fatal("Grab was not retried after API recovery")
	}
}
