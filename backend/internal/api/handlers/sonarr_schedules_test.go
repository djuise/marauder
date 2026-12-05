package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/artyomsv/marauder/backend/internal/db/repo"
	"github.com/artyomsv/marauder/backend/internal/domain"
	"github.com/google/uuid"
)

type linkScheduleFake struct {
	bound            int
	instanceID       uuid.UUID
	seriesID, season int
}

func (f *linkScheduleFake) ListByUser(context.Context, uuid.UUID) ([]repo.SonarrSchedule, error) {
	return nil, nil
}
func (f *linkScheduleFake) Bind(context.Context, uuid.UUID, uuid.UUID, int, int, int) error {
	return nil
}
func (f *linkScheduleFake) BindManual(_ context.Context, _ uuid.UUID, inst uuid.UUID, series, season int) error {
	f.bound++
	f.instanceID = inst
	f.seriesID = series
	f.season = season
	return nil
}
func (f *linkScheduleFake) Unbind(context.Context, uuid.UUID, uuid.UUID) error { return nil }

func TestManualSonarrBindingValidatesOwnerSeasonAndSafety(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v3/series" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"id":7,"title":"Actual Show","seasons":[{"seasonNumber":2}]}]`))
	}))
	defer server.Close()
	owner, instanceID := uuid.New(), uuid.New()
	inst := &domain.SonarrInstance{ID: instanceID, URL: server.URL, APIKey: "test", Enabled: true, OwnerUserID: &owner}
	store := &linkScheduleFake{}
	h := &SonarrSchedules{Store: store, Instances: &fakeSonarrInstances{getByID: inst}, Clients: &fakeClientsLookup{client: &domain.Client{ClientName: "qbittorrent"}}}
	topic := &domain.Topic{ID: uuid.New(), UserID: owner, ReplaceOnUpdate: true, ReplaceDeleteData: false}
	if perr := h.BindTopic(context.Background(), owner, topic, linkRequest{InstanceID: instanceID, SeriesID: 7, SeasonNumber: 2}); perr != nil {
		t.Fatal(perr)
	}
	if store.bound != 1 || store.seriesID != 7 || store.season != 2 {
		t.Fatalf("bind=%+v", store)
	}
	if perr := h.BindTopic(context.Background(), uuid.New(), topic, linkRequest{InstanceID: instanceID, SeriesID: 7, SeasonNumber: 2}); perr == nil {
		t.Fatal("foreign instance accepted")
	}
	if perr := h.BindTopic(context.Background(), owner, topic, linkRequest{InstanceID: instanceID, SeriesID: 7, SeasonNumber: 1}); perr == nil {
		t.Fatal("unlisted season accepted")
	}
	topic.ReplaceDeleteData = true
	if perr := h.BindTopic(context.Background(), owner, topic, linkRequest{InstanceID: instanceID, SeriesID: 7, SeasonNumber: 2}); perr == nil {
		t.Fatal("unsafe replacement accepted")
	}
}

func TestCreateManualSonarrTopicParksBeforeFirstCheck(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"id":7,"title":"Actual Show","seasons":[{"seasonNumber":2}]}]`))
	}))
	defer server.Close()
	owner, instanceID := uuid.New(), uuid.New()
	store := &fakeTopicStore{}
	links := &linkScheduleFake{}
	client := &fakeClientsLookup{client: &domain.Client{ClientName: "qbittorrent"}}
	h := &Topics{Topics: store, Clients: client, SonarrLinks: &SonarrSchedules{Store: links, Instances: &fakeSonarrInstances{getByID: &domain.SonarrInstance{ID: instanceID, URL: server.URL, Enabled: true, OwnerUserID: &owner}}, Clients: client}}
	no := false
	yes := true
	w := httptest.NewRecorder()
	h.Create(w, authedReq(t, owner, createTopicReq{URL: "fake-create://topic/manual-sonarr", SonarrLink: &linkRequest{InstanceID: instanceID, SeriesID: 7, SeasonNumber: 2}, ReplaceOnUpdate: &yes, ReplaceDeleteData: &no, OnlyNewFiles: true}))
	if w.Code != http.StatusCreated {
		t.Fatalf("create status=%d body=%s", w.Code, w.Body.String())
	}
	if store.created == nil || store.created.NextCheckAt.Year() != 2100 || links.bound != 1 {
		t.Fatalf("topic was not parked and bound: topic=%+v binds=%d", store.created, links.bound)
	}
}
