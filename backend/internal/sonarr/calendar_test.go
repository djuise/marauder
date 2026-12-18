package sonarr

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/artyomsv/marauder/backend/internal/db/repo"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

type warningSchedules struct{ *fakeSchedules }

func (s *warningSchedules) SetWarning(_ context.Context, topicID uuid.UUID, warning string) error {
	item := s.items[topicID]
	item.LastWarning = warning
	s.items[topicID] = item
	return nil
}

func TestCalendarKeepsUnmatchedVideoWarningAfterEpisodeImport(t *testing.T) {
	today := time.Now().UTC().Truncate(24 * time.Hour)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/calendar":
			_ = json.NewEncoder(w).Encode([]Episode{})
		case "/api/v3/episode":
			_ = json.NewEncoder(w).Encode([]Episode{{ID: 31, SeriesID: 7, SeasonNumber: 1, EpisodeNumber: 1,
				AirDate: today.Format("2006-01-02"), HasFile: true, EpisodeFileID: 91}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	inst := baseInstance(srv.URL, uuid.New())
	manualID, unlistedID, transientID := uuid.New(), uuid.New(), uuid.New()
	store := &warningSchedules{&fakeSchedules{items: map[uuid.UUID]repo.SonarrSchedule{
		manualID:    {TopicID: manualID, InstanceID: inst.ID, SeriesID: 7, SeasonNumber: 1, State: "checking", LastWarning: unrecognizedVideoWarning},
		unlistedID:  {TopicID: unlistedID, InstanceID: inst.ID, SeriesID: 7, SeasonNumber: 1, State: "checking", LastWarning: "Sonarr does not list S01E09 for this series. Review the episode catalogue or handle this video manually."},
		transientID: {TopicID: transientID, InstanceID: inst.ID, SeriesID: 7, SeasonNumber: 1, State: "checking", LastWarning: "temporary error"},
	}}}
	p := New(zerolog.Nop(), nil, nil, nil, nil, nil, nil, 5*time.Second)
	p.SetSchedules(store)
	p.syncCalendar(context.Background(), inst)
	if got := store.items[manualID]; got.State != "season_complete" || got.LastWarning != unrecognizedVideoWarning {
		t.Fatalf("manual video warning lost: %+v", got)
	}
	if got := store.items[unlistedID]; got.State != "season_complete" || got.LastWarning == "" {
		t.Fatalf("unlisted episode warning lost: %+v", got)
	}
	if got := store.items[transientID]; got.State != "season_complete" || got.LastWarning != "" {
		t.Fatalf("transient warning was not cleared: %+v", got)
	}
}

func TestPlanSeason(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	schedule := repo.SonarrSchedule{SeasonNumber: 2, FirstEpisodeNumber: 3}
	episode := func(number int, date string, imported bool) Episode {
		e := Episode{SeriesID: 9, SeasonNumber: 2, EpisodeNumber: number, AirDate: date}
		if imported {
			e.HasFile = true
			e.EpisodeFileID = number + 100
		}
		return e
	}
	tests := []struct {
		name      string
		episodes  []Episode
		wantState string
		wantDate  string
	}{
		{"wait before air date", []Episode{episode(3, "2026-12-06", false)}, "waiting", "2026-12-06"},
		{"check on air date", []Episode{episode(3, "2026-12-04", false)}, "checking", "2026-12-04"},
		{"keep checking after torrent update", []Episode{episode(3, "2026-12-04", false)}, "checking", "2026-12-04"},
		{"both same-day episodes must import", []Episode{episode(3, "2026-12-04", true), episode(4, "2026-12-04", false)}, "checking", "2026-12-04"},
		{"import waits for next episode", []Episode{episode(3, "2026-12-04", true), episode(4, "2026-12-11", false)}, "waiting", "2026-12-11"},
		{"postponed date waits", []Episode{episode(3, "2026-12-09", false)}, "waiting", "2026-12-09"},
		{"hasFile without file id is unconfirmed", []Episode{{SeasonNumber: 2, EpisodeNumber: 3, AirDate: "2026-12-04", HasFile: true}}, "checking", "2026-12-04"},
		{"season complete", []Episode{episode(3, "2026-12-04", true)}, "season_complete", ""},
		{"future season stays visible without checking old torrent", []Episode{episode(3, "2026-12-04", true), {SeriesID: 9, SeasonNumber: 3, EpisodeNumber: 1, AirDate: "2027-01-01"}}, "season_complete", "2027-01-01"},
		{"unknown date stays pending", []Episode{episode(3, "", false)}, "pending", ""},
		{"previous episodes excluded", []Episode{episode(1, "2026-11-01", false), episode(3, "2026-12-11", false)}, "waiting", "2026-12-11"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			state, next := planSeason(now, schedule, tt.episodes)
			if state != tt.wantState {
				t.Errorf("state=%q, want %q", state, tt.wantState)
			}
			gotDate := ""
			if next != nil {
				gotDate = next.Format("2006-01-02")
			}
			if gotDate != tt.wantDate {
				t.Errorf("date=%q, want %q", gotDate, tt.wantDate)
			}
		})
	}
	t.Run("empty episode list cannot end active checks", func(t *testing.T) {
		previous := now.Add(-24 * time.Hour)
		schedule.State = "checking"
		schedule.NextEpisodeAt = &previous
		state, next := planSeason(now, schedule, nil)
		if state != "checking" || next == nil || !next.Equal(previous) {
			t.Fatalf("state=%q next=%v, want active cached check window", state, next)
		}
	})
}

func TestCalendarAPIErrorKeepsLastKnownSchedule(t *testing.T) {
	for _, failedPath := range []string{"/api/v3/calendar", "/api/v3/episode"} {
		t.Run(failedPath, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == failedPath {
					http.Error(w, "temporary failure", http.StatusServiceUnavailable)
					return
				}
				_, _ = w.Write([]byte(`[]`))
			}))
			defer srv.Close()
			id := uuid.New()
			inst := baseInstance(srv.URL, uuid.New())
			old := time.Now().UTC().Truncate(24 * time.Hour).Add(7 * 24 * time.Hour)
			store := &fakeSchedules{items: map[uuid.UUID]repo.SonarrSchedule{id: {
				TopicID: id, InstanceID: inst.ID, SeriesID: 7, SeasonNumber: 2,
				FirstEpisodeNumber: 3, State: "waiting", NextEpisodeAt: &old,
			}}}
			p := New(zerolog.Nop(), nil, nil, nil, nil, nil, nil, 5*time.Second)
			p.SetSchedules(store)
			p.syncCalendar(context.Background(), inst)
			got := store.items[id]
			if got.State != "waiting" || got.NextEpisodeAt == nil || !got.NextEpisodeAt.Equal(old) {
				t.Fatalf("API error changed schedule: %+v", got)
			}
		})
	}
}

func TestCachedAirDateActivatesWhenSonarrIsUnavailable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	id := uuid.New()
	inst := baseInstance(srv.URL, uuid.New())
	yesterday := time.Now().UTC().Add(-24 * time.Hour)
	store := &fakeSchedules{items: map[uuid.UUID]repo.SonarrSchedule{id: {
		TopicID: id, InstanceID: inst.ID, SeriesID: 7, SeasonNumber: 2,
		FirstEpisodeNumber: 3, State: "waiting", NextEpisodeAt: &yesterday,
	}}}
	p := New(zerolog.Nop(), nil, nil, nil, nil, nil, nil, 5*time.Second)
	p.SetSchedules(store)
	p.syncCalendar(context.Background(), inst)
	if got := store.items[id].State; got != "checking" {
		t.Fatalf("cached air date failed to activate checks during API outage: %s", got)
	}
}
