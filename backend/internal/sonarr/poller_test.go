package sonarr

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"github.com/artyomsv/marauder/backend/internal/crypto"
	"github.com/artyomsv/marauder/backend/internal/db/repo"
	"github.com/artyomsv/marauder/backend/internal/domain"
	"github.com/artyomsv/marauder/backend/internal/plugins/registry"
)

// --- fake tracker registered for the whole sonarr test binary -------------

type pollerFakeTracker struct{}

func (pollerFakeTracker) Name() string        { return "faketracker-test" }
func (pollerFakeTracker) DisplayName() string { return "Fake Tracker" }
func (pollerFakeTracker) CanParse(u string) bool {
	return strings.HasPrefix(u, "https://faketracker.test/")
}
func (pollerFakeTracker) Parse(context.Context, string) (*domain.Topic, error) {
	return &domain.Topic{DisplayName: "Placeholder", Extra: map[string]any{}}, nil
}
func (pollerFakeTracker) Check(context.Context, *domain.Topic, *domain.TrackerCredential) (*domain.Check, error) {
	return nil, nil
}
func (pollerFakeTracker) Download(context.Context, *domain.Topic, *domain.Check, *domain.TrackerCredential) (*domain.Payload, error) {
	return nil, nil
}

func init() { registry.RegisterTracker(pollerFakeTracker{}) }

// pollerMirrorTracker additionally implements registry.WithDomains so tests
// can verify processURL canonicalizes a mirror-host grab URL before its
// topics.GetByURL dedup pre-check. mirrortracker.test is the canonical
// (first) domain; mirrortracker-alt.test is a known mirror.
type pollerMirrorTracker struct{}

func (pollerMirrorTracker) Name() string        { return "mirrortracker-test" }
func (pollerMirrorTracker) DisplayName() string { return "Mirror Tracker" }
func (pollerMirrorTracker) CanParse(u string) bool {
	return strings.HasPrefix(u, "https://mirrortracker.test/") || strings.HasPrefix(u, "https://mirrortracker-alt.test/")
}
func (pollerMirrorTracker) Parse(context.Context, string) (*domain.Topic, error) {
	return &domain.Topic{DisplayName: "Placeholder", Extra: map[string]any{}}, nil
}
func (pollerMirrorTracker) Check(context.Context, *domain.Topic, *domain.TrackerCredential) (*domain.Check, error) {
	return nil, nil
}
func (pollerMirrorTracker) Download(context.Context, *domain.Topic, *domain.Check, *domain.TrackerCredential) (*domain.Payload, error) {
	return nil, nil
}
func (pollerMirrorTracker) Domains() []string {
	return []string{"mirrortracker.test", "mirrortracker-alt.test"}
}

func init() { registry.RegisterTracker(pollerMirrorTracker{}) }

// --- fakes ---------------------------------------------------------------

// fakeInstances mimics repo.SonarrInstances: ListEnabled filters by Enabled and
// applies the per-instance cursor; UpdateCursor records the advance.
type fakeInstances struct {
	list    []domain.SonarrInstance
	cursors map[uuid.UUID]*time.Time
}

func (f *fakeInstances) ListEnabled(context.Context, *crypto.MasterKey) ([]domain.SonarrInstance, error) {
	out := []domain.SonarrInstance{}
	for _, inst := range f.list {
		if !inst.Enabled {
			continue
		}
		if c, ok := f.cursors[inst.ID]; ok {
			inst.LastSeenAt = c
		}
		out = append(out, inst)
	}
	return out, nil
}

func (f *fakeInstances) UpdateCursor(_ context.Context, id uuid.UUID, t time.Time) error {
	if f.cursors == nil {
		f.cursors = map[uuid.UUID]*time.Time{}
	}
	tt := t
	f.cursors[id] = &tt
	return nil
}

type fakeAdmin struct{ id uuid.UUID }

func (f fakeAdmin) GetInitialAdmin(context.Context) (*domain.User, error) {
	return &domain.User{ID: f.id}, nil
}

type fakeTopics struct {
	byURL         map[string]*domain.Topic
	created       []*domain.Topic
	updated       []*domain.Topic
	getErrForURL  string
	createErrOnce error
	updateErrOnce error
	// names records the display-name argument of each Update call (nil = the
	// caller is not renaming).
	names []*string
	// follows records the follow-flag argument of each Update call (nil = the
	// caller is leaving it alone).
	follows []*bool
	// intervals records the check-interval argument of each Update call.
	intervals []*int
	// folders records the folder name argument of each Update call.
	folders []*repo.FolderNamePolicy
}

func (f *fakeTopics) Create(_ context.Context, t *domain.Topic) (*domain.Topic, error) {
	if f.createErrOnce != nil {
		err := f.createErrOnce
		f.createErrOnce = nil
		return nil, err
	}
	t.ID = uuid.New()
	f.created = append(f.created, t)
	if f.byURL == nil {
		f.byURL = map[string]*domain.Topic{}
	}
	f.byURL[t.URL] = t
	return t, nil
}
func (f *fakeTopics) GetByURL(_ context.Context, _ uuid.UUID, url string) (*domain.Topic, error) {
	if url == f.getErrForURL {
		return nil, errors.New("database unavailable")
	}
	if t, ok := f.byURL[url]; ok {
		return t, nil
	}
	return nil, repo.ErrNotFound
}
func (f *fakeTopics) Update(_ context.Context, id, _ uuid.UUID, displayName *string,
	clientID, notifierID *uuid.UUID, downloadDir, category string,
	checkIntervalSec *int, flags repo.TopicFlags, folder *repo.FolderNamePolicy, extra map[string]any,
) (*domain.Topic, error) {
	if f.updateErrOnce != nil {
		err := f.updateErrOnce
		f.updateErrOnce = nil
		return nil, err
	}
	name := ""
	if displayName != nil {
		name = *displayName
	}
	updated := &domain.Topic{
		ID:                        id,
		DisplayName:               name,
		ClientID:                  clientID,
		NotifierID:                notifierID,
		DownloadDir:               downloadDir,
		Category:                  category,
		ReplaceOnUpdate:           flags.ReplaceOnUpdate,
		ReplaceDeleteData:         flags.ReplaceDeleteData,
		NotifyOnly:                flags.NotifyOnly,
		NotifyOnlyAnnounceCurrent: flags.NotifyOnlyAnnounceCurrent,
		AddPausedOnUpdate:         flags.AddPausedOnUpdate,
		OnlyNewFiles:              flags.OnlyNewFiles,
		Extra:                     extra,
	}
	f.updated = append(f.updated, updated)
	for url, current := range f.byURL {
		if current.ID == id {
			updated.URL = url
			f.byURL[url] = updated
			break
		}
	}
	f.names = append(f.names, displayName)
	f.follows = append(f.follows, flags.FollowTrackerTitle)
	f.intervals = append(f.intervals, checkIntervalSec)
	f.folders = append(f.folders, folder)
	return updated, nil
}

// --- helpers -------------------------------------------------------------

const fakeURL = "https://faketracker.test/forum/viewtopic.php?t=9"

func historyServer(records []HistoryRecord) *httptest.Server {
	// Most poller tests exercise a current Sonarr series without repeating
	// eligibility fixtures. Individual eligibility tests provide their own API.
	for i := range records {
		if records[i].EpisodeID == 0 {
			records[i].EpisodeID = 31
		}
	}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/history/since":
			_ = json.NewEncoder(w).Encode(records)
		case "/api/v3/episode/31":
			_ = json.NewEncoder(w).Encode(Episode{ID: 31, SeriesID: 7, SeasonNumber: 1, EpisodeNumber: 1})
		case "/api/v3/series/7":
			_ = json.NewEncoder(w).Encode(Series{ID: 7, Status: "continuing"})
		case "/api/v3/episode":
			_ = json.NewEncoder(w).Encode([]Episode{{ID: 31, SeriesID: 7, SeasonNumber: 1, EpisodeNumber: 1, AirDate: time.Now().UTC().AddDate(0, 0, 1).Format("2006-01-02")}})
		default:
			http.NotFound(w, r)
		}
	}))
}

// countingHistoryServer also reports how many times it was hit.
func countingHistoryServer(records []HistoryRecord) (*httptest.Server, *int32) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&hits, 1)
		_ = json.NewEncoder(w).Encode(records)
	}))
	return srv, &hits
}

func baseInstance(serverURL string, owner uuid.UUID) domain.SonarrInstance {
	return domain.SonarrInstance{
		ID: uuid.New(), Name: "TV", Enabled: true, URL: serverURL, APIKey: "k",
		PollIntervalSec: 900, OwnerUserID: &owner, DefaultCategory: "tv-sonarr",
	}
}

func newTestPoller(s instancesStore, a adminResolver, ts topicsStore) *Poller {
	// nil creds: these tests exercise the poll loop, not credential warming.
	// A nil store resolves anonymously, which is what every fake tracker here
	// does anyway. nil settings: no instance default, so a created topic
	// starts with follow-the-tracker-title off.
	return New(zerolog.Nop(), nil, s, a, ts, nil, nil, 5*time.Second)
}

func TestPoller_RetriesFailedGrabWithoutDuplicatingEarlierTopic(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	firstURL := fakeURL
	secondURL := "https://faketracker.test/forum/viewtopic.php?t=10"
	srv := historyServer([]HistoryRecord{
		{ID: 1, Date: now, Data: HistoryData{NzbInfoURL: firstURL}},
		{ID: 2, Date: now.Add(time.Second), Data: HistoryData{NzbInfoURL: secondURL}},
	})
	defer srv.Close()
	owner := uuid.New()
	past := now.Add(-time.Hour)
	inst := baseInstance(srv.URL, owner)
	inst.LastSeenAt = &past
	instances := &fakeInstances{}
	topics := &fakeTopics{}
	p := newTestPoller(instances, fakeAdmin{}, topics)
	// The first record succeeds. Fail the second record's lookup so the next
	// poll must replay the first record as an idempotent duplicate.
	topics.byURL = map[string]*domain.Topic{}
	topics.getErrForURL = secondURL
	p.pollOnce(context.Background(), inst)
	if instances.cursors != nil {
		t.Fatal("cursor advanced past a failed Grab")
	}
	if len(topics.created) != 1 {
		t.Fatalf("created = %d, want first topic only", len(topics.created))
	}
	topics.getErrForURL = ""
	p.pollOnce(context.Background(), inst)
	if len(topics.created) != 2 {
		t.Fatalf("created = %d, want exactly two distinct topics after retry", len(topics.created))
	}
	if got := instances.cursors[inst.ID]; got == nil || !got.Equal(now.Add(time.Second)) {
		t.Fatalf("cursor = %v, want final Grab date", got)
	}
	inst.LastSeenAt = instances.cursors[inst.ID]
	p.pollOnce(context.Background(), inst)
	if len(topics.created) != 2 {
		t.Fatalf("repeated poll created duplicate topics: %d", len(topics.created))
	}
}

func TestPoller_RetriesFailedExistingTopicUpdate(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	srv := historyServer([]HistoryRecord{{
		ID: 1, Date: now, Data: HistoryData{NzbInfoURL: fakeURL, TorrentInfoHash: "new-hash"},
	}})
	defer srv.Close()
	owner := uuid.New()
	past := now.Add(-time.Hour)
	inst := baseInstance(srv.URL, owner)
	inst.LastSeenAt = &past
	instances := &fakeInstances{}
	topics := &fakeTopics{
		byURL: map[string]*domain.Topic{fakeURL: {
			ID: uuid.New(), URL: fakeURL, Extra: map[string]any{"source": "sonarr", domain.TopicExtraSonarrInfoHash: "old-hash"},
		}},
		updateErrOnce: errors.New("database unavailable"),
	}
	p := newTestPoller(instances, fakeAdmin{}, topics)
	p.pollOnce(context.Background(), inst)
	if instances.cursors != nil || len(topics.updated) != 0 {
		t.Fatal("failed update advanced cursor or changed topic")
	}
	p.pollOnce(context.Background(), inst)
	if len(topics.updated) != 1 || instances.cursors[inst.ID] == nil {
		t.Fatalf("retry did not update topic and cursor: updates=%d cursor=%v", len(topics.updated), instances.cursors[inst.ID])
	}
}

func TestPoller_RetriesFailedTopicCreation(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	srv := historyServer([]HistoryRecord{{ID: 1, Date: now, Data: HistoryData{NzbInfoURL: fakeURL}}})
	defer srv.Close()
	owner := uuid.New()
	past := now.Add(-time.Hour)
	inst := baseInstance(srv.URL, owner)
	inst.LastSeenAt = &past
	instances := &fakeInstances{}
	topics := &fakeTopics{createErrOnce: errors.New("insert failed")}
	p := newTestPoller(instances, fakeAdmin{}, topics)
	p.pollOnce(context.Background(), inst)
	if instances.cursors != nil || len(topics.created) != 0 {
		t.Fatal("failed creation advanced cursor or created a topic")
	}
	p.pollOnce(context.Background(), inst)
	if len(topics.created) != 1 || instances.cursors[inst.ID] == nil {
		t.Fatalf("retry did not create topic and advance cursor: created=%d cursor=%v", len(topics.created), instances.cursors[inst.ID])
	}
}

type fakeSchedules struct {
	items       map[uuid.UUID]repo.SonarrSchedule
	bindErrOnce error
	unlinked    []*domain.Topic
}

func (f *fakeSchedules) Bind(_ context.Context, topicID, instanceID uuid.UUID, seriesID, season, episode int) error {
	if f.bindErrOnce != nil {
		err := f.bindErrOnce
		f.bindErrOnce = nil
		return err
	}
	if f.items == nil {
		f.items = map[uuid.UUID]repo.SonarrSchedule{}
	}
	f.items[topicID] = repo.SonarrSchedule{TopicID: topicID, InstanceID: instanceID, SeriesID: seriesID, SeasonNumber: season, FirstEpisodeNumber: episode, State: "pending"}
	return nil
}

func (f *fakeSchedules) ListByInstance(_ context.Context, id uuid.UUID) ([]repo.SonarrSchedule, error) {
	out := []repo.SonarrSchedule{}
	for _, item := range f.items {
		if item.InstanceID == id {
			out = append(out, item)
		}
	}
	return out, nil
}

func (f *fakeSchedules) ListUnlinkedByUser(_ context.Context, _ uuid.UUID) ([]*domain.Topic, error) {
	return f.unlinked, nil
}

func (f *fakeSchedules) ActivateDue(_ context.Context, id uuid.UUID, now time.Time) error {
	for topicID, item := range f.items {
		if item.InstanceID == id && item.State == "waiting" && item.NextEpisodeAt != nil && !item.NextEpisodeAt.After(now) {
			item.State = "checking"
			f.items[topicID] = item
		}
	}
	return nil
}

func (f *fakeSchedules) SetState(_ context.Context, topicID uuid.UUID, state string, next *time.Time) error {
	item := f.items[topicID]
	item.State, item.NextEpisodeAt = state, next
	f.items[topicID] = item
	return nil
}

func TestPoller_CalendarBindingRetryAndImport(t *testing.T) {
	today := time.Now().UTC().Truncate(24 * time.Hour)
	var imported atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/history/since":
			_ = json.NewEncoder(w).Encode([]HistoryRecord{
				{ID: 1, Date: today.Add(time.Hour), EpisodeID: 31, Data: HistoryData{NzbInfoURL: fakeURL}},
				{ID: 2, Date: today.Add(time.Hour + time.Second), EpisodeID: 32, SourceTitle: "latest variant", Data: HistoryData{NzbInfoURL: fakeURL}},
			})
		case "/api/v3/episode/31":
			_ = json.NewEncoder(w).Encode(Episode{ID: 31, SeriesID: 7, SeasonNumber: 2, EpisodeNumber: 3})
		case "/api/v3/episode/32":
			_ = json.NewEncoder(w).Encode(Episode{ID: 32, SeriesID: 7, SeasonNumber: 2, EpisodeNumber: 4})
		case "/api/v3/series/7":
			_ = json.NewEncoder(w).Encode(Series{ID: 7, Status: "continuing"})
		case "/api/v3/calendar", "/api/v3/episode":
			fileID := 0
			if imported.Load() {
				fileID = 91
			}
			_ = json.NewEncoder(w).Encode([]Episode{{ID: 31, SeriesID: 7, SeasonNumber: 2, EpisodeNumber: 3, AirDate: today.Format("2006-01-02"), HasFile: imported.Load(), EpisodeFileID: fileID}, {ID: 32, SeriesID: 7, SeasonNumber: 2, EpisodeNumber: 4, AirDate: today.Add(7 * 24 * time.Hour).Format("2006-01-02")}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	owner := uuid.New()
	past := today.Add(-time.Hour)
	inst := baseInstance(srv.URL, owner)
	inst.LastSeenAt = &past
	instances := &fakeInstances{}
	topics := &fakeTopics{}
	schedules := &fakeSchedules{bindErrOnce: errors.New("write failed")}
	p := newTestPoller(instances, fakeAdmin{}, topics)
	p.SetSchedules(schedules)
	p.pollOnce(context.Background(), inst)
	if instances.cursors != nil || len(topics.created) != 1 {
		t.Fatalf("failed bind advanced cursor or duplicated topic: cursor=%v created=%d", instances.cursors, len(topics.created))
	}
	if topics.created[0].NextCheckAt.Year() != 2100 {
		t.Fatalf("new topic checked before calendar binding: %s", topics.created[0].NextCheckAt)
	}
	p.pollOnce(context.Background(), inst)
	if instances.cursors[inst.ID] == nil || len(topics.created) != 1 {
		t.Fatalf("binding retry failed: cursor=%v created=%d", instances.cursors, len(topics.created))
	}
	p.syncCalendar(context.Background(), inst)
	item := schedules.items[topics.created[0].ID]
	if item.SeriesID != 7 || item.SeasonNumber != 2 || item.State != "checking" {
		t.Fatalf("schedule=%+v", item)
	}
	if item.FirstEpisodeNumber != 3 {
		t.Fatalf("same-day pack started at episode %d, want 3", item.FirstEpisodeNumber)
	}
	imported.Store(true)
	p.syncCalendar(context.Background(), inst)
	if got := schedules.items[topics.created[0].ID]; got.State != "waiting" || got.NextEpisodeAt == nil {
		t.Fatalf("after import=%+v", got)
	}
}

func TestPoller_BackfillsOldSonarrTopicAndRetriesHistoryFailure(t *testing.T) {
	created := time.Now().UTC().Add(-48 * time.Hour)
	var fail atomic.Bool
	fail.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v3/history/since":
			if fail.Swap(false) {
				http.Error(w, "temporary", http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode([]HistoryRecord{
				{ID: 1, Date: created.Add(time.Minute), EpisodeID: 31, Data: HistoryData{NzbInfoURL: fakeURL}},
				{ID: 2, Date: created.Add(2 * time.Minute), EpisodeID: 32, Data: HistoryData{NzbInfoURL: fakeURL}},
			})
		case "/api/v3/episode/31":
			_ = json.NewEncoder(w).Encode(Episode{ID: 31, SeriesID: 7, SeasonNumber: 2, EpisodeNumber: 3})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	owner := uuid.New()
	inst := baseInstance(srv.URL, owner)
	old := &domain.Topic{ID: uuid.New(), UserID: owner, URL: fakeURL, CreatedAt: created, Extra: map[string]any{"source": "sonarr"}}
	store := &fakeSchedules{unlinked: []*domain.Topic{old}}
	p := newTestPoller(&fakeInstances{}, fakeAdmin{}, &fakeTopics{})
	p.SetSchedules(store)
	p.backfillOldTopics(context.Background(), inst)
	if len(store.items) != 0 {
		t.Fatal("history API error created a schedule")
	}
	p.backfillOldTopics(context.Background(), inst)
	got := store.items[old.ID]
	if got.InstanceID != inst.ID || got.SeriesID != 7 || got.SeasonNumber != 2 || got.FirstEpisodeNumber != 3 {
		t.Fatalf("backfilled schedule=%+v", got)
	}
}

// --- single-instance behaviour (via pollOnce) ----------------------------

func TestPoller_CreatesTopic(t *testing.T) {
	srv := historyServer([]HistoryRecord{
		{
			ID: 1, Date: time.Now().UTC(), SourceTitle: "Example S01E01 / Example [AVC][1]",
			Data: HistoryData{NzbInfoURL: fakeURL, TorrentInfoHash: "initial-hash"},
		},
	})
	defer srv.Close()

	owner := uuid.New()
	past := time.Now().Add(-time.Hour).UTC()
	inst := baseInstance(srv.URL, owner)
	inst.LastSeenAt = &past
	fi := &fakeInstances{}
	ts := &fakeTopics{}

	newTestPoller(fi, fakeAdmin{}, ts).pollOnce(context.Background(), inst)

	if len(ts.created) != 1 {
		t.Fatalf("want 1 created, got %d", len(ts.created))
	}
	if ts.created[0].Category != "tv-sonarr" {
		t.Errorf("default category not applied: %q", ts.created[0].Category)
	}
	if ts.created[0].Extra["source"] != "sonarr" {
		t.Errorf("topic should be tagged source=sonarr, got %v", ts.created[0].Extra["source"])
	}
	if ts.created[0].Extra[domain.TopicExtraSonarrInfoHash] != "initial-hash" {
		t.Errorf("Sonarr infohash not preserved: %v", ts.created[0].Extra[domain.TopicExtraSonarrInfoHash])
	}
	if ts.created[0].Extra[domain.TopicExtraSonarrSourceTitle] != "Example S01E01 / Example [AVC][1]" {
		t.Errorf("Sonarr source title not preserved: %v", ts.created[0].Extra[domain.TopicExtraSonarrSourceTitle])
	}
	if c := fi.cursors[inst.ID]; c == nil || !c.After(past) {
		t.Errorf("cursor not advanced")
	}
}

// fakeSettings supplies the instance defaults a new topic starts with.
type fakeSettings struct{ defaultOn bool }

func (f *fakeSettings) Get(context.Context) (*repo.InstanceSettings, error) {
	return &repo.InstanceSettings{DefaultFollowTrackerTitle: f.defaultOn}, nil
}

// TestPoller_Create_InheritsTheInstanceDefault covers the path the tests
// above never exercise: every one of them passes a nil settings store, but a
// Sonarr-created topic is an ordinary topic and starts from the instance
// default when the operator turned it on.
func TestPoller_Create_InheritsTheInstanceDefault(t *testing.T) {
	srv := historyServer([]HistoryRecord{
		{
			ID: 1, Date: time.Now().UTC(), SourceTitle: "Example S01E01 / Example [AVC][1]",
			Data: HistoryData{NzbInfoURL: fakeURL, TorrentInfoHash: "initial-hash"},
		},
	})
	defer srv.Close()

	owner := uuid.New()
	past := time.Now().Add(-time.Hour).UTC()
	inst := baseInstance(srv.URL, owner)
	inst.LastSeenAt = &past
	ts := &fakeTopics{}

	p := New(zerolog.Nop(), nil, &fakeInstances{}, fakeAdmin{}, ts, &fakeCredStore{},
		&fakeSettings{defaultOn: true}, 5*time.Second)
	p.pollOnce(context.Background(), inst)

	if len(ts.created) != 1 {
		t.Fatalf("want 1 created, got %d", len(ts.created))
	}
	if !ts.created[0].FollowTrackerTitle {
		t.Error("created.FollowTrackerTitle = false, want the instance default applied")
	}
}

func TestPoller_SeasonPackDedup(t *testing.T) {
	now := time.Now().UTC()
	srv := historyServer([]HistoryRecord{
		{
			ID: 3, Date: now, SourceTitle: "newest AVC grab",
			Data: HistoryData{NzbInfoURL: fakeURL, TorrentInfoHash: "newest-hash"},
		},
		{
			ID: 2, Date: now.Add(-time.Minute), SourceTitle: "older HEVC grab",
			Data: HistoryData{NzbInfoURL: fakeURL, TorrentInfoHash: "older-hash"},
		},
		{
			ID: 1, Date: now.Add(-2 * time.Minute), SourceTitle: "oldest HEVC grab",
			Data: HistoryData{NzbInfoURL: fakeURL, TorrentInfoHash: "oldest-hash"},
		},
	})
	defer srv.Close()

	owner := uuid.New()
	past := now.Add(-time.Hour)
	inst := baseInstance(srv.URL, owner)
	inst.LastSeenAt = &past
	ts := &fakeTopics{}

	newTestPoller(&fakeInstances{}, fakeAdmin{}, ts).pollOnce(context.Background(), inst)

	if len(ts.created) != 1 {
		t.Fatalf("season pack (3 records, 1 url) should create 1 topic, got %d", len(ts.created))
	}
	if ts.created[0].Extra[domain.TopicExtraSonarrInfoHash] != "newest-hash" ||
		ts.created[0].Extra[domain.TopicExtraSonarrSourceTitle] != "newest AVC grab" {
		t.Errorf("dedup should retain newest grab metadata, got %#v", ts.created[0].Extra)
	}
}

func TestPoller_DuplicateSkipped(t *testing.T) {
	srv := historyServer([]HistoryRecord{
		{ID: 1, Date: time.Now().UTC(), Data: HistoryData{NzbInfoURL: fakeURL}},
	})
	defer srv.Close()

	owner := uuid.New()
	past := time.Now().Add(-time.Hour).UTC()
	inst := baseInstance(srv.URL, owner)
	inst.LastSeenAt = &past
	ts := &fakeTopics{byURL: map[string]*domain.Topic{
		fakeURL: {ID: uuid.New(), URL: fakeURL, Category: "tv-sonarr"},
	}}

	newTestPoller(&fakeInstances{}, fakeAdmin{}, ts).pollOnce(context.Background(), inst)

	if len(ts.created) != 0 || len(ts.updated) != 0 {
		t.Errorf("existing topic must be left alone: created=%d updated=%d", len(ts.created), len(ts.updated))
	}
}

func TestPoller_ExistingTopicRefreshesVariantMetadata(t *testing.T) {
	srv := historyServer([]HistoryRecord{
		{
			ID: 1, Date: time.Now().UTC(), SourceTitle: "new AVC grab",
			Data: HistoryData{NzbInfoURL: fakeURL, TorrentInfoHash: "new-hash"},
		},
	})
	defer srv.Close()

	owner := uuid.New()
	past := time.Now().Add(-time.Hour).UTC()
	inst := baseInstance(srv.URL, owner)
	inst.LastSeenAt = &past
	ts := &fakeTopics{byURL: map[string]*domain.Topic{
		fakeURL: {
			ID: uuid.New(), URL: fakeURL, DisplayName: "Existing",
			Category: "manual-category", DownloadDir: "/manual",
			Extra: map[string]any{
				"source":                           topicSourceSonarr,
				"provider":                         "aniliberty",
				"alias":                            "example",
				domain.TopicExtraSonarrInfoHash:    "old-hash",
				domain.TopicExtraSonarrSourceTitle: "old HEVC grab",
			},
		},
	}}

	newTestPoller(&fakeInstances{}, fakeAdmin{}, ts).pollOnce(context.Background(), inst)

	if len(ts.updated) != 1 {
		t.Fatalf("want 1 metadata update, got %d", len(ts.updated))
	}
	updated := ts.updated[0]
	// The poller never renames and never edits the follow choice: both go as
	// nil so a user edit saved since the read cannot be undone by this write
	// (a stale name would read as a rename and disable following).
	if ts.names[0] != nil || ts.follows[0] != nil {
		t.Errorf("Update carried name=%v follow=%v, want both nil", ts.names[0], ts.follows[0])
	}
	if updated.Extra[domain.TopicExtraSonarrInfoHash] != "new-hash" ||
		updated.Extra[domain.TopicExtraSonarrSourceTitle] != "new AVC grab" {
		t.Errorf("variant metadata not refreshed: %#v", updated.Extra)
	}
	if updated.Extra["provider"] != "aniliberty" || updated.Extra["alias"] != "example" {
		t.Errorf("tracker metadata not preserved: %#v", updated.Extra)
	}
	if updated.Category != "manual-category" || updated.DownloadDir != "/manual" {
		t.Errorf("UpdateExisting=false must preserve routing, got category=%q dir=%q",
			updated.Category, updated.DownloadDir)
	}
	// The poller never edits the interval. Passing the one it read would write
	// that stale read back over an edit the user saved meanwhile (PR #209, M-2).
	if ts.intervals[0] != nil {
		t.Errorf("poller must not pass a check interval, got %d", *ts.intervals[0])
	}
	// Same for the folder name setting (issue #225).
	if ts.folders[0] != nil {
		t.Errorf("poller must not pass a folder name policy, got %+v", *ts.folders[0])
	}
}

func TestPoller_MirrorURLFindsExistingCanonicalTopic(t *testing.T) {
	const canonicalURL = "https://mirrortracker.test/topic/9"
	const mirrorURL = "https://mirrortracker-alt.test/topic/9"

	srv := historyServer([]HistoryRecord{
		{
			ID: 1, Date: time.Now().UTC(), SourceTitle: "new AVC grab",
			// Sonarr's indexer reports the mirror host, not the canonical one.
			Data: HistoryData{NzbInfoURL: mirrorURL, TorrentInfoHash: "new-hash"},
		},
	})
	defer srv.Close()

	owner := uuid.New()
	past := time.Now().Add(-time.Hour).UTC()
	inst := baseInstance(srv.URL, owner)
	inst.LastSeenAt = &past
	ts := &fakeTopics{byURL: map[string]*domain.Topic{
		// The topic is stored under its canonical URL (as BuildAndCreate
		// would have persisted it), not the mirror URL Sonarr reports.
		canonicalURL: {
			ID: uuid.New(), URL: canonicalURL, DisplayName: "Existing",
			Extra: map[string]any{
				"source":                           topicSourceSonarr,
				domain.TopicExtraSonarrInfoHash:    "old-hash",
				domain.TopicExtraSonarrSourceTitle: "old grab",
			},
		},
	}}

	newTestPoller(&fakeInstances{}, fakeAdmin{}, ts).pollOnce(context.Background(), inst)

	if len(ts.created) != 0 {
		t.Fatalf("mirror-host grab must dedup against the canonical topic, not create a duplicate; got %d created", len(ts.created))
	}
	if len(ts.updated) != 1 {
		t.Fatalf("want the canonical topic's variant metadata refreshed, got %d updates", len(ts.updated))
	}
	if ts.updated[0].Extra[domain.TopicExtraSonarrInfoHash] != "new-hash" ||
		ts.updated[0].Extra[domain.TopicExtraSonarrSourceTitle] != "new AVC grab" {
		t.Errorf("variant metadata not refreshed via mirror URL: %#v", ts.updated[0].Extra)
	}
}

func TestPoller_ManualTopicDoesNotRefreshVariantMetadata(t *testing.T) {
	srv := historyServer([]HistoryRecord{
		{
			ID: 1, Date: time.Now().UTC(), SourceTitle: "new AVC grab",
			Data: HistoryData{NzbInfoURL: fakeURL, TorrentInfoHash: "new-hash"},
		},
	})
	defer srv.Close()

	owner := uuid.New()
	past := time.Now().Add(-time.Hour).UTC()
	inst := baseInstance(srv.URL, owner)
	inst.LastSeenAt = &past
	inst.UpdateExisting = true
	inst.DefaultCategory = "sonarr"
	ts := &fakeTopics{byURL: map[string]*domain.Topic{
		fakeURL: {
			ID: uuid.New(), URL: fakeURL, DisplayName: "Manual", Category: "manual",
			Extra: map[string]any{"provider": "aniliberty", "alias": "example", "sonarr_linked": true},
		},
	}}

	newTestPoller(&fakeInstances{}, fakeAdmin{}, ts).pollOnce(context.Background(), inst)

	if len(ts.updated) != 0 {
		t.Fatalf("manual topic must not be pinned to Sonarr's variant, got %d updates", len(ts.updated))
	}
}

func TestMergeSonarrTopicExtraNoOp(t *testing.T) {
	existing := map[string]any{
		"provider":                         "aniliberty",
		domain.TopicExtraSonarrInfoHash:    "same-hash",
		domain.TopicExtraSonarrSourceTitle: "same title",
	}
	merged, changed := mergeSonarrTopicExtra(existing, HistoryRecord{
		SourceTitle: "same title",
		Data:        HistoryData{TorrentInfoHash: "same-hash"},
	})

	if changed {
		t.Fatal("matching Sonarr metadata must be a no-op")
	}
	if merged["provider"] != "aniliberty" {
		t.Fatalf("existing tracker metadata was not preserved: %#v", merged)
	}
}

func TestPoller_UpdateExistingRealigns(t *testing.T) {
	srv := historyServer([]HistoryRecord{
		{ID: 1, Date: time.Now().UTC(), Data: HistoryData{NzbInfoURL: fakeURL}},
	})
	defer srv.Close()

	owner := uuid.New()
	past := time.Now().Add(-time.Hour).UTC()
	inst := baseInstance(srv.URL, owner)
	inst.LastSeenAt = &past
	inst.UpdateExisting = true
	inst.DefaultCategory = "tv-sonarr"
	ts := &fakeTopics{byURL: map[string]*domain.Topic{
		fakeURL: {
			ID: uuid.New(), URL: fakeURL, Category: "old-category", // differs
			NotifyOnly: true, NotifyOnlyAnnounceCurrent: true,
			AddPausedOnUpdate: true, OnlyNewFiles: true,
		},
	}}

	newTestPoller(&fakeInstances{}, fakeAdmin{}, ts).pollOnce(context.Background(), inst)

	if len(ts.updated) != 1 {
		t.Fatalf("want 1 realign update, got %d", len(ts.updated))
	}
	if !ts.updated[0].NotifyOnly || !ts.updated[0].NotifyOnlyAnnounceCurrent {
		t.Errorf("notify-only flags not preserved: NotifyOnly=%t NotifyOnlyAnnounceCurrent=%t",
			ts.updated[0].NotifyOnly, ts.updated[0].NotifyOnlyAnnounceCurrent)
	}
	if !ts.updated[0].AddPausedOnUpdate || !ts.updated[0].OnlyNewFiles {
		t.Errorf("update-policy flags not preserved: AddPausedOnUpdate=%t OnlyNewFiles=%t",
			ts.updated[0].AddPausedOnUpdate, ts.updated[0].OnlyNewFiles)
	}
}

func TestPoller_NonMatchingURLIgnored(t *testing.T) {
	srv := historyServer([]HistoryRecord{
		{ID: 1, Date: time.Now().UTC(), Data: HistoryData{NzbInfoURL: "https://unknown.example/x"}},
	})
	defer srv.Close()

	owner := uuid.New()
	past := time.Now().Add(-time.Hour).UTC()
	inst := baseInstance(srv.URL, owner)
	inst.LastSeenAt = &past
	ts := &fakeTopics{}

	newTestPoller(&fakeInstances{}, fakeAdmin{}, ts).pollOnce(context.Background(), inst)

	if len(ts.created) != 0 {
		t.Errorf("unmatched URL must not create a topic, got %d", len(ts.created))
	}
}

func TestPoller_DisallowedTrackerSkipped(t *testing.T) {
	srv := historyServer([]HistoryRecord{
		{ID: 1, Date: time.Now().UTC(), Data: HistoryData{NzbInfoURL: fakeURL}},
	})
	defer srv.Close()

	owner := uuid.New()
	past := time.Now().Add(-time.Hour).UTC()
	inst := baseInstance(srv.URL, owner)
	inst.LastSeenAt = &past
	inst.AllowedTrackers = []string{"some-other-tracker"}
	ts := &fakeTopics{}

	newTestPoller(&fakeInstances{}, fakeAdmin{}, ts).pollOnce(context.Background(), inst)

	if len(ts.created) != 0 {
		t.Errorf("disallowed tracker must be skipped, got %d created", len(ts.created))
	}
}

func TestPoller_FailOpenOnSonarrError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	owner := uuid.New()
	past := time.Now().Add(-time.Hour).UTC()
	inst := baseInstance(srv.URL, owner)
	inst.LastSeenAt = &past
	fi := &fakeInstances{}
	ts := &fakeTopics{}

	newTestPoller(fi, fakeAdmin{}, ts).pollOnce(context.Background(), inst)

	if fi.cursors[inst.ID] != nil {
		t.Errorf("cursor must NOT advance when Sonarr errors")
	}
	if len(ts.created) != 0 {
		t.Errorf("no topics on Sonarr error")
	}
}

func TestPoller_FirstRunGoesForward(t *testing.T) {
	srv := historyServer([]HistoryRecord{
		{ID: 1, Date: time.Now().UTC(), Data: HistoryData{NzbInfoURL: fakeURL}},
	})
	defer srv.Close()

	owner := uuid.New()
	inst := baseInstance(srv.URL, owner)
	inst.LastSeenAt = nil // no cursor yet
	fi := &fakeInstances{}
	ts := &fakeTopics{}

	newTestPoller(fi, fakeAdmin{}, ts).pollOnce(context.Background(), inst)

	if len(ts.created) != 0 {
		t.Errorf("first run must go-forward (import nothing), got %d created", len(ts.created))
	}
	if fi.cursors[inst.ID] == nil {
		t.Errorf("first run must initialise the cursor")
	}
}

// --- multi-instance behaviour (via tick) ---------------------------------

func TestPoller_PollsEachEnabledInstanceWithOwnCursor(t *testing.T) {
	now := time.Now().UTC()
	srv := historyServer([]HistoryRecord{
		{ID: 1, Date: now, Data: HistoryData{NzbInfoURL: fakeURL}},
	})
	defer srv.Close()

	owner := uuid.New()
	past := now.Add(-time.Hour)
	tv := baseInstance(srv.URL, owner)
	tv.Name = "TV"
	anime := baseInstance(srv.URL, owner)
	anime.Name = "Anime"
	fi := &fakeInstances{
		list:    []domain.SonarrInstance{tv, anime},
		cursors: map[uuid.UUID]*time.Time{tv.ID: &past, anime.ID: &past},
	}
	ts := &fakeTopics{}

	newTestPoller(fi, fakeAdmin{}, ts).tick(context.Background(), map[uuid.UUID]time.Time{})

	if c := fi.cursors[tv.ID]; c == nil || !c.After(past) {
		t.Errorf("TV cursor not advanced independently")
	}
	if c := fi.cursors[anime.ID]; c == nil || !c.After(past) {
		t.Errorf("Anime cursor not advanced independently")
	}
}

func TestPoller_SkipsDisabledInstance(t *testing.T) {
	now := time.Now().UTC()
	srv := historyServer([]HistoryRecord{
		{ID: 1, Date: now, Data: HistoryData{NzbInfoURL: fakeURL}},
	})
	defer srv.Close()

	owner := uuid.New()
	past := now.Add(-time.Hour)
	on := baseInstance(srv.URL, owner)
	off := baseInstance(srv.URL, owner)
	off.Enabled = false
	fi := &fakeInstances{
		list:    []domain.SonarrInstance{on, off},
		cursors: map[uuid.UUID]*time.Time{on.ID: &past, off.ID: &past},
	}
	ts := &fakeTopics{}

	newTestPoller(fi, fakeAdmin{}, ts).tick(context.Background(), map[uuid.UUID]time.Time{})

	if c := fi.cursors[on.ID]; c == nil || !c.After(past) {
		t.Errorf("enabled instance should have polled and advanced cursor")
	}
	if c := fi.cursors[off.ID]; c == nil || !c.Equal(past) {
		t.Errorf("disabled instance cursor must be untouched")
	}
}

func TestPoller_ReenabledInstancePollsImmediately(t *testing.T) {
	now := time.Now().UTC()
	srv, hits := countingHistoryServer([]HistoryRecord{
		{ID: 1, Date: now, Data: HistoryData{NzbInfoURL: fakeURL}},
	})
	defer srv.Close()

	owner := uuid.New()
	past := now.Add(-time.Hour)
	inst := baseInstance(srv.URL, owner) // 900s interval
	fi := &fakeInstances{
		list:    []domain.SonarrInstance{inst},
		cursors: map[uuid.UUID]*time.Time{inst.ID: &past},
	}
	p := newTestPoller(fi, fakeAdmin{}, &fakeTopics{})

	lastPolled := map[uuid.UUID]time.Time{}
	p.tick(context.Background(), lastPolled) // enabled → polled (hit 1)
	fi.list[0].Enabled = false
	p.tick(context.Background(), lastPolled) // disabled → pruned from lastPolled
	fi.list[0].Enabled = true
	p.tick(context.Background(), lastPolled) // re-enabled → pruned, so polls now (hit 2)

	if got := atomic.LoadInt32(hits); got != 2 {
		t.Errorf("re-enabled instance must poll immediately (lastPolled pruned): got %d hits, want 2", got)
	}
}

func TestPoller_PerInstanceIntervalDue(t *testing.T) {
	now := time.Now().UTC()
	srv, hits := countingHistoryServer([]HistoryRecord{
		{ID: 1, Date: now, Data: HistoryData{NzbInfoURL: fakeURL}},
	})
	defer srv.Close()

	owner := uuid.New()
	past := now.Add(-time.Hour)
	inst := baseInstance(srv.URL, owner) // 900s interval
	fi := &fakeInstances{
		list:    []domain.SonarrInstance{inst},
		cursors: map[uuid.UUID]*time.Time{inst.ID: &past},
	}
	ts := &fakeTopics{}
	p := newTestPoller(fi, fakeAdmin{}, ts)

	lastPolled := map[uuid.UUID]time.Time{}
	p.tick(context.Background(), lastPolled) // due (never polled) → 1 hit
	p.tick(context.Background(), lastPolled) // within interval → skipped

	if got := atomic.LoadInt32(hits); got != 1 {
		t.Errorf("instance within its interval must not be re-polled: got %d hits, want 1", got)
	}
}

// --- credential-aware metadata resolution --------------------------------

// pollerGatedTracker is a login-gated WithMetadata tracker, like Toloka: it
// resolves a real title and poster only when handed a credential, and answers
// a guest with the empty stub the real site serves.
type pollerGatedTracker struct {
	gotCreds chan *domain.TrackerCredential
}

func (pollerGatedTracker) Name() string        { return "gatedtracker-test" }
func (pollerGatedTracker) DisplayName() string { return "Gated Tracker" }
func (pollerGatedTracker) CanParse(u string) bool {
	return strings.HasPrefix(u, "https://gatedtracker.test/")
}
func (pollerGatedTracker) Parse(context.Context, string) (*domain.Topic, error) {
	return &domain.Topic{DisplayName: "Gated topic 9"}, nil
}
func (pollerGatedTracker) Check(context.Context, *domain.Topic, *domain.TrackerCredential) (*domain.Check, error) {
	return nil, nil
}
func (pollerGatedTracker) Download(context.Context, *domain.Topic, *domain.Check, *domain.TrackerCredential) (*domain.Payload, error) {
	return nil, nil
}
func (pollerGatedTracker) Login(context.Context, *domain.TrackerCredential) error { return nil }
func (pollerGatedTracker) Verify(context.Context, *domain.TrackerCredential) (bool, error) {
	return true, nil
}
func (g pollerGatedTracker) ResolveMetadata(_ context.Context, _ string, creds *domain.TrackerCredential) (*registry.Metadata, error) {
	g.gotCreds <- creds
	if creds == nil {
		return &registry.Metadata{}, nil // the guest stub: empty title, no poster
	}
	return &registry.Metadata{Title: "Real Release Name", ImageURL: "https://img.test/p.jpg"}, nil
}

var gatedTrackerCreds = make(chan *domain.TrackerCredential, 4)

func init() { registry.RegisterTracker(pollerGatedTracker{gotCreds: gatedTrackerCreds}) }

// fakeCredStore satisfies trackercreds.Store.
type fakeCredStore struct{ cred *domain.TrackerCredential }

func (f *fakeCredStore) GetForTracker(context.Context, uuid.UUID, string) (*domain.TrackerCredential, error) {
	return f.cred, nil
}

// pollerMasterKey is a real key: the poller's master field is the concrete
// *crypto.MasterKey the instances store also needs, so the warm cannot be
// handed a stub decryptor here.
func pollerMasterKey(t *testing.T) *crypto.MasterKey {
	t.Helper()
	mk, err := crypto.LoadMasterKey(base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32))))
	if err != nil {
		t.Fatalf("load master key: %v", err)
	}
	return mk
}

func drainCreds(t *testing.T) *domain.TrackerCredential {
	t.Helper()
	select {
	case c := <-gatedTrackerCreds:
		return c
	default:
		t.Fatal("ResolveMetadata was never called")
		return nil
	}
}

// TestPoller_ResolvesMetadataAsTheOwner. A login-gated tracker answers a guest
// with a stub rather than an error, so an anonymous resolve does not fail — it
// succeeds at reading nothing, and the topic lands with a placeholder name and
// no image. The scheduler self-heals a placeholder name on the first check;
// nothing ever backfills the image.
func TestPoller_ResolvesMetadataAsTheOwner(t *testing.T) {
	const gatedURL = "https://gatedtracker.test/t9"
	srv := historyServer([]HistoryRecord{
		{ID: 1, Date: time.Now().UTC(), Data: HistoryData{NzbInfoURL: gatedURL}},
	})
	defer srv.Close()

	owner := uuid.New()
	past := time.Now().Add(-time.Hour).UTC()
	inst := baseInstance(srv.URL, owner)
	inst.LastSeenAt = &past
	ts := &fakeTopics{}
	mk := pollerMasterKey(t)
	enc, nonce, err := mk.Encrypt([]byte("hunter2"))
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}
	cred := &domain.TrackerCredential{
		ID: uuid.New(), UserID: owner, TrackerName: "gatedtracker-test",
		Username: "user", SecretEnc: enc, SecretNonce: nonce,
	}

	p := New(zerolog.Nop(), mk, &fakeInstances{}, fakeAdmin{}, ts, &fakeCredStore{cred: cred}, nil, 5*time.Second)
	p.pollOnce(context.Background(), inst)

	if got := drainCreds(t); got == nil {
		t.Fatal("the resolve ran anonymously; a gated tracker returns a stub to a guest")
	} else if got.Username != "user" {
		t.Errorf("resolved as %q, want the topic owner's credential", got.Username)
	}
	if len(ts.created) != 1 {
		t.Fatalf("want 1 created, got %d", len(ts.created))
	}
	if ts.created[0].DisplayName != "Real Release Name" {
		t.Errorf("DisplayName = %q, want the resolved title", ts.created[0].DisplayName)
	}
	if ts.created[0].ImageURL != "https://img.test/p.jpg" {
		t.Errorf("ImageURL = %q, want the resolved poster", ts.created[0].ImageURL)
	}
	if ts.created[0].DisplayNameIsPlaceholder {
		t.Error("a resolved name must not be flagged a placeholder")
	}
}

// TestPoller_NoCredentialStored_StillCreatesTheTopic: a Sonarr grab must become
// a topic even when the poster cannot be fetched. Fail-open, not fail-closed.
func TestPoller_NoCredentialStored_StillCreatesTheTopic(t *testing.T) {
	const gatedURL = "https://gatedtracker.test/t10"
	srv := historyServer([]HistoryRecord{
		{ID: 1, Date: time.Now().UTC(), Data: HistoryData{NzbInfoURL: gatedURL}},
	})
	defer srv.Close()

	owner := uuid.New()
	past := time.Now().Add(-time.Hour).UTC()
	inst := baseInstance(srv.URL, owner)
	inst.LastSeenAt = &past
	ts := &fakeTopics{}

	p := New(zerolog.Nop(), pollerMasterKey(t), &fakeInstances{}, fakeAdmin{}, ts, &fakeCredStore{}, nil, 5*time.Second)
	p.pollOnce(context.Background(), inst)

	if got := drainCreds(t); got != nil {
		t.Errorf("resolved with %+v, want nil when nothing is stored", got)
	}
	if len(ts.created) != 1 {
		t.Fatalf("want the topic created anyway, got %d", len(ts.created))
	}
	if !ts.created[0].DisplayNameIsPlaceholder {
		t.Error("an unresolved name must be flagged a placeholder so the scheduler self-heals it")
	}
}
