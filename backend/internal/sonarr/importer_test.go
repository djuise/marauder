package sonarr

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/artyomsv/marauder/backend/internal/crypto"
	"github.com/artyomsv/marauder/backend/internal/db/repo"
	"github.com/artyomsv/marauder/backend/internal/domain"
	_ "github.com/artyomsv/marauder/backend/internal/plugins/clients/qbittorrent"
	"github.com/google/uuid"
)

type importScheduleFake struct {
	mu      sync.Mutex
	claims  map[string]bool
	warning string
}

func (f *importScheduleFake) SetWarning(_ context.Context, _ uuid.UUID, msg string) error {
	f.warning = msg
	return nil
}
func (f *importScheduleFake) ClaimImport(_ context.Context, _ uuid.UUID, _, path string, _ time.Duration) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.claims[path] {
		return false, nil
	}
	f.claims[path] = true
	return true, nil
}
func (f *importScheduleFake) ReleaseImport(_ context.Context, _ uuid.UUID, _, path string) error {
	delete(f.claims, path)
	return nil
}

type importTopicFake struct{ topic *domain.Topic }

func (f importTopicFake) GetByID(_ context.Context, _ uuid.UUID, _ *uuid.UUID) (*domain.Topic, error) {
	return f.topic, nil
}

type importDeliveryFake struct{ delivery *domain.TopicDelivery }

func (f importDeliveryFake) LatestOther(_ context.Context, _ uuid.UUID, _ string) (*domain.TopicDelivery, error) {
	return f.delivery, nil
}

type importClientFake struct{ client *domain.Client }

func (f importClientFake) GetByID(_ context.Context, _, _ uuid.UUID) (*domain.Client, error) {
	return f.client, nil
}
func (f importClientFake) GetDefault(_ context.Context, _ uuid.UUID) (*domain.Client, error) {
	return f.client, nil
}

func TestImporter_TitleMismatchUsesExplicitEpisodeAndCopy(t *testing.T) {
	const hash = "abcdef123456"
	const file = "Unrelated.Release.S01E06.mkv"
	const extra = "Making.Of.mp4"
	const unlisted = "Айда!.S01E09.Film.o.filme.1080.WEB-DL.x264.mkv"
	var commands int
	includeExtra := true
	includeUnlisted := false
	downloadPath := "/downloads/Pack"
	seriesPath := ""
	progress := 1.0
	rejection := "Series title mismatch; automatic import is not possible"
	allowed := true
	quality := `{"quality":{"id":4,"name":"HDTV-1080p"},"revision":{"version":1,"real":0}}`
	sonarrServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v3/manualimport":
			candidate := fmt.Sprintf(`{"path":%q,"relativePath":"%s","downloadId":"%s","quality":%s,"languages":[{"id":1,"name":"English"}],"releaseType":"seasonPack","rejections":[]}`, filepath.Join(downloadPath, file), file, hash, quality)
			if r.Method == http.MethodGet {
				if includeUnlisted {
					fmt.Fprintf(w, `[{"relativePath":%q,"path":%q},%s]`, unlisted, filepath.Join(downloadPath, unlisted), candidate)
				} else {
					fmt.Fprint(w, "["+candidate+"]")
				}
			} else {
				candidate = fmt.Sprintf(`{"path":%q,"relativePath":"%s","downloadId":"%s","quality":%s,"languages":[{"id":1,"name":"English"}],"releaseType":"seasonPack","rejections":[{"reason":%q}]}`, filepath.Join(downloadPath, file), file, hash, quality, rejection)
				if rejection == "" {
					candidate = fmt.Sprintf(`{"path":%q,"relativePath":"%s","downloadId":"%s","quality":%s,"languages":[{"id":1,"name":"English"}],"releaseType":"seasonPack","rejections":[]}`, filepath.Join(downloadPath, file), file, hash, quality)
				}
				fmt.Fprint(w, "["+candidate+"]")
			}
		case "/api/v3/series":
			fmt.Fprintf(w, `[{"id":7,"title":"Actual Series","path":%q,"qualityProfileId":1}]`, seriesPath)
		case "/api/v3/episode":
			fmt.Fprint(w, `[{"id":6,"seasonNumber":1,"episodeNumber":6,"hasFile":false,"episodeFileId":0}]`)
		case "/api/v3/qualityprofile/1":
			fmt.Fprintf(w, `{"items":[{"quality":{"id":4},"allowed":%t}]}`, allowed)
		case "/api/v3/command":
			var body struct {
				Name       string `json:"name"`
				ImportMode string `json:"importMode"`
				Files      []struct {
					SeriesID   int    `json:"seriesId"`
					EpisodeIDs []int  `json:"episodeIds"`
					DownloadID string `json:"downloadId"`
				} `json:"files"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if body.Name != "ManualImport" || body.ImportMode != "copy" || len(body.Files) != 1 || body.Files[0].SeriesID != 7 || len(body.Files[0].EpisodeIDs) != 1 || body.Files[0].EpisodeIDs[0] != 6 || body.Files[0].DownloadID != hash {
				t.Errorf("unsafe command: %+v", body)
			}
			commands++
			fmt.Fprint(w, `{"id":99}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer sonarrServer.Close()
	qbitServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			fmt.Fprint(w, "Ok.")
		case "/api/v2/torrents/files":
			if includeUnlisted {
				fmt.Fprintf(w, `[{"index":0,"name":"Pack/%s","size":123,"priority":1,"progress":%g},{"index":1,"name":"Pack/%s","size":123,"priority":1,"progress":1}]`, file, progress, unlisted)
			} else if includeExtra {
				fmt.Fprintf(w, `[{"index":0,"name":"Pack/%s","size":123,"priority":1,"progress":%g},{"index":1,"name":"Pack/%s","size":123,"priority":1,"progress":1}]`, file, progress, extra)
			} else {
				fmt.Fprintf(w, `[{"index":0,"name":"Pack/%s","size":123,"priority":1,"progress":%g}]`, file, progress)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer qbitServer.Close()
	master, err := crypto.LoadMasterKey(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	enc, nonce, err := master.Encrypt([]byte(fmt.Sprintf(`{"url":%q,"username":"admin","password":"secret"}`, qbitServer.URL)))
	if err != nil {
		t.Fatal(err)
	}
	topicID, clientID, userID := uuid.New(), uuid.New(), uuid.New()
	store := &importScheduleFake{claims: map[string]bool{}}
	importer := &Importer{Schedules: store, Topics: importTopicFake{&domain.Topic{ID: topicID, UserID: userID}}, Deliveries: importDeliveryFake{&domain.TopicDelivery{TopicID: topicID, Infohash: hash, ClientID: &clientID}}, Clients: importClientFake{&domain.Client{ID: clientID, UserID: userID, ClientName: "qbittorrent", ConfigEnc: enc, ConfigNonce: nonce}}, Master: master}
	schedule := repo.SonarrSchedule{TopicID: topicID, SeriesID: 7, SeasonNumber: 1, State: "checking", TopicStatus: "active"}
	episodes := []Episode{{ID: 6, SeasonNumber: 1, EpisodeNumber: 6}}
	inst := domain.SonarrInstance{URL: sonarrServer.URL, APIKey: "test-key"}
	if err := importer.Try(context.Background(), inst, schedule, episodes); err != nil {
		t.Fatal(err)
	}
	if store.warning != unrecognizedVideoWarning {
		t.Fatalf("extra video warning lost after episode import: %q", store.warning)
	}
	includeExtra = false
	if err := importer.Try(context.Background(), inst, schedule, episodes); err != nil {
		t.Fatal(err)
	}
	if store.warning != "" {
		t.Fatalf("resolved extra video warning remained: %q", store.warning)
	}
	includeUnlisted = true
	if err := importer.Try(context.Background(), inst, schedule, episodes); err != nil {
		t.Fatal(err)
	}
	if store.warning != "Sonarr does not list S01E09 for this series. Review the episode catalogue or handle this video manually." {
		t.Fatalf("unlisted episode warning = %q", store.warning)
	}
	includeUnlisted = false
	if commands != 1 {
		t.Fatalf("commands=%d, want 1", commands)
	}
	episodes[0].HasFile = true
	episodes[0].EpisodeFileID = 100
	if err := importer.Try(context.Background(), inst, schedule, episodes); err != nil {
		t.Fatal(err)
	}
	if commands != 1 {
		t.Fatalf("imported episode was queued again")
	}
	episodes[0].HasFile = false
	episodes[0].EpisodeFileID = 0
	store.claims = map[string]bool{}
	progress = .5
	if err := importer.Try(context.Background(), inst, schedule, episodes); err != nil {
		t.Fatal(err)
	}
	if commands != 1 {
		t.Fatal("incomplete file was imported")
	}
	progress = 1
	rejection = "Quality not allowed by profile"
	if err := importer.Try(context.Background(), inst, schedule, episodes); err != nil {
		t.Fatal(err)
	}
	if commands != 1 {
		t.Fatal("Sonarr quality rejection was ignored")
	}
	rejection = ""
	allowed = false
	if err := importer.Try(context.Background(), inst, schedule, episodes); err != nil {
		t.Fatal(err)
	}
	if commands != 1 {
		t.Fatal("Sonarr quality profile was ignored")
	}
	root := t.TempDir()
	downloadPath = filepath.Join(root, "downloads", "Pack")
	seriesPath = filepath.Join(root, "series", "Ayda")
	for _, dir := range []string{downloadPath, seriesPath} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(downloadPath, unlisted), make([]byte, 123), 0644); err != nil {
		t.Fatal(err)
	}
	importer.ExtrasRoot = root
	schedule.State = "season_complete"
	includeUnlisted = true
	if err := importer.Try(context.Background(), inst, schedule, episodes); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(seriesPath, "behind the scenes", unlisted)); err != nil {
		t.Fatalf("completed documentary not visible to Jellyfin: %v", err)
	}
	if commands != 1 {
		t.Fatal("extra triggered Sonarr import")
	}
}
