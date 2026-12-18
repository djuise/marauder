package sonarr

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/artyomsv/marauder/backend/internal/crypto"
	"github.com/artyomsv/marauder/backend/internal/db/repo"
	"github.com/artyomsv/marauder/backend/internal/domain"
	"github.com/artyomsv/marauder/backend/internal/plugins/registry"
	"github.com/google/uuid"
)

type importScheduleStore interface {
	SetWarning(context.Context, uuid.UUID, string) error
	ClaimImport(context.Context, uuid.UUID, string, string, time.Duration) (bool, error)
}

const (
	unmatchedEpisodeVideoWarning = "Sonarr import paused: a completed file could not be matched to episodes."
	unrecognizedVideoWarning     = "Sonarr did not recognize a downloaded video file as an episode. Review extra videos in qBittorrent and Sonarr manually."
)

func needsManualVideoReview(warning string) bool {
	return warning == unmatchedEpisodeVideoWarning || warning == unrecognizedVideoWarning ||
		strings.HasPrefix(warning, "Sonarr does not list ") || strings.HasPrefix(warning, "Jellyfin extra could not be linked:")
}

// Importer handles files that Sonarr cannot identify from a release title.
// Every candidate must pass Sonarr's own reprocess decisions and its quality
// profile. It never requests a move or deletes a download.
type Importer struct {
	Schedules importScheduleStore
	Topics    interface {
		GetByID(context.Context, uuid.UUID, *uuid.UUID) (*domain.Topic, error)
	}
	Deliveries interface {
		LatestOther(context.Context, uuid.UUID, string) (*domain.TopicDelivery, error)
	}
	Clients interface {
		GetByID(context.Context, uuid.UUID, uuid.UUID) (*domain.Client, error)
		GetDefault(context.Context, uuid.UUID) (*domain.Client, error)
	}
	Master *crypto.MasterKey
	// ExtrasRoot enables linking completed documentary videos into Jellyfin's
	// "behind the scenes" folder. Sonarr download and series paths must both
	// be visible under this absolute, writable media root.
	ExtrasRoot string
	// ExtrasPathMap maps Sonarr container paths to paths visible to Marauder.
	// Format: /downloads=/mnt/media/downloads;/series=/mnt/media/series.
	ExtrasPathMap string
}

func (i *Importer) warn(ctx context.Context, id uuid.UUID, msg string) {
	_ = i.Schedules.SetWarning(ctx, id, msg)
}

func (i *Importer) Try(ctx context.Context, inst domain.SonarrInstance, schedule repo.SonarrSchedule, episodes []Episode) error {
	if schedule.TopicStatus == string(domain.TopicStatusPaused) || (schedule.State != "checking" && i.ExtrasRoot == "") {
		return nil
	}
	topic, err := i.Topics.GetByID(ctx, schedule.TopicID, nil)
	if err != nil || topic == nil {
		return err
	}
	delivery, err := i.Deliveries.LatestOther(ctx, topic.ID, "")
	if err != nil || delivery == nil {
		return err
	}
	var clientConfig *domain.Client
	if delivery.ClientID != nil {
		clientConfig, err = i.Clients.GetByID(ctx, *delivery.ClientID, topic.UserID)
	} else {
		clientConfig, err = i.Clients.GetDefault(ctx, topic.UserID)
	}
	if err != nil {
		return err
	}
	if clientConfig.ClientName != "qbittorrent" {
		i.warn(ctx, topic.ID, "Automatic Sonarr import requires qBittorrent file completion data.")
		return nil
	}
	raw, err := i.Master.Decrypt(clientConfig.ConfigEnc, clientConfig.ConfigNonce)
	if err != nil {
		return err
	}
	selector, ok := registry.GetClient(clientConfig.ClientName).(registry.WithFileSelection)
	if !ok {
		return errors.New("qBittorrent file list is unavailable")
	}
	files, err := selector.Files(ctx, raw, delivery.Infohash)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return nil
	}
	sonarrClient := NewClient(inst.URL, inst.APIKey, 10*time.Second)
	candidates, err := sonarrClient.ManualImportCandidates(ctx, delivery.Infohash, schedule.SeriesID)
	if err != nil {
		return err
	}
	if len(candidates) == 0 {
		i.warn(ctx, topic.ID, "Sonarr cannot see this qBittorrent download. Check its category and remote path mapping.")
		return nil
	}
	series, err := sonarrClient.Series(ctx)
	if err != nil {
		return err
	}
	profileID := 0
	seriesPath := ""
	for _, s := range series {
		if s.ID == schedule.SeriesID {
			profileID = s.QualityProfileID
			seriesPath = s.Path
			break
		}
	}
	if profileID <= 0 {
		return fmt.Errorf("linked Sonarr series is unavailable")
	}
	imported := map[int]bool{}
	episodeIDs := map[int]int{}
	for _, ep := range episodes {
		if ep.SeasonNumber == schedule.SeasonNumber {
			imported[ep.EpisodeNumber] = ep.HasFile && ep.EpisodeFileID > 0
			episodeIDs[ep.EpisodeNumber] = ep.ID
		}
	}
	warning := ""
	warn := func(msg string) {
		if warning == "" {
			warning = msg
		}
	}
	seenVideo := make(map[string]bool, len(candidates))
	for _, candidate := range candidates {
		relative := candidate.RelativePath
		if relative == "" {
			relative = path.Base(strings.ReplaceAll(candidate.Path, "\\", "/"))
		}
		if file, matched := completedClientFile(files, relative); matched {
			seenVideo[file.Path] = true
		}
		if i.ExtrasRoot != "" && isDocumentaryExtra(relative) {
			file, matched := completedClientFile(files, relative)
			if matched && file.Wanted && file.Progress >= 1 && file.Size > 0 {
				if !candidateMatchesClientPath(candidate.Path, file.Path) {
					warn("Jellyfin extra could not be linked: Sonarr and qBittorrent file paths do not match")
				} else if err := linkDocumentaryExtra(i.ExtrasRoot, remapSonarrPath(candidate.Path, i.ExtrasPathMap), remapSonarrPath(seriesPath, i.ExtrasPathMap), file.Size); err != nil {
					warn("Jellyfin extra could not be linked: " + err.Error())
				}
			}
			continue
		}
		if schedule.State != "checking" {
			if isVideoFile(relative) {
				numbers, parsed := FileEpisodeNumbers(relative, schedule.SeasonNumber)
				if !parsed {
					warn(unmatchedEpisodeVideoWarning)
				} else {
					for _, n := range numbers {
						if episodeIDs[n] <= 0 {
							warn(fmt.Sprintf("Sonarr does not list S%02dE%02d for this series. Review the episode catalogue or handle this video manually.", schedule.SeasonNumber, n))
							break
						}
					}
				}
			}
			continue
		}
		numbers, ok := FileEpisodeNumbers(relative, schedule.SeasonNumber)
		if !ok {
			warn(unmatchedEpisodeVideoWarning)
			continue
		}
		ids := make([]int, 0, len(numbers))
		allPresent, anyPresent := true, false
		for _, n := range numbers {
			if episodeIDs[n] <= 0 {
				warn(fmt.Sprintf("Sonarr does not list S%02dE%02d for this series. Review the episode catalogue or handle this video manually.", schedule.SeasonNumber, n))
				ok = false
				break
			}
			ids = append(ids, episodeIDs[n])
			allPresent = allPresent && imported[n]
			anyPresent = anyPresent || imported[n]
		}
		if !ok {
			continue
		}
		if anyPresent && !allPresent {
			warn("Sonarr import paused: a multi-episode file overlaps existing library files.")
			continue
		}
		if allPresent {
			continue
		}
		file, matched := completedClientFile(files, relative)
		if !matched || !file.Wanted || file.Progress < 1 {
			continue
		}
		if candidate.Path == "" || candidate.DownloadID == "" || len(candidate.Quality) == 0 || len(candidate.Languages) == 0 {
			warn("Sonarr import paused: missing file metadata from Sonarr.")
			continue
		}
		choice := ManualImportChoice{ManualImportCandidate: candidate, SeriesID: schedule.SeriesID, SeasonNumber: schedule.SeasonNumber, EpisodeIDs: ids}
		checked, err := sonarrClient.ReprocessImport(ctx, choice)
		if err != nil {
			return err
		}
		blocked := ""
		for _, rejection := range checked.Rejections {
			if !titleMismatchOnly(rejection.Reason) {
				blocked = rejection.Reason
				break
			}
		}
		if blocked != "" {
			warn("Sonarr rejected the file: " + blocked)
			continue
		}
		if checked.Path != choice.Path || checked.DownloadID != choice.DownloadID {
			warn("Sonarr import paused: file identity changed during validation.")
			continue
		}
		if len(checked.Quality) == 0 || len(checked.Languages) == 0 {
			warn("Sonarr import paused: quality or language could not be determined.")
			continue
		}
		allowed, err := sonarrClient.QualityAllowed(ctx, profileID, checked.Quality)
		if err != nil {
			return err
		}
		if !allowed {
			warn("Sonarr quality profile does not allow this file.")
			continue
		}
		// Sonarr's normal Completed Download Handling may race this poll.
		// Re-read the selected IDs immediately before queuing: never ask the
		// manual importer to replace an episode that has since appeared.
		fresh, err := sonarrClient.Episodes(ctx, schedule.SeriesID)
		if err != nil {
			return err
		}
		stillMissing := map[int]bool{}
		for _, ep := range fresh {
			if ep.SeasonNumber == schedule.SeasonNumber {
				stillMissing[ep.ID] = !ep.HasFile || ep.EpisodeFileID <= 0
			}
		}
		for _, id := range ids {
			if !stillMissing[id] {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		choice.Quality = checked.Quality
		choice.Languages = checked.Languages
		choice.ReleaseGroup = checked.ReleaseGroup
		choice.IndexerFlags = checked.IndexerFlags
		choice.ReleaseType = checked.ReleaseType
		claimed, err := i.Schedules.ClaimImport(ctx, topic.ID, delivery.Infohash, candidate.Path, 30*time.Minute)
		if err != nil {
			return err
		}
		if !claimed {
			continue
		}
		if err := sonarrClient.QueueManualImport(ctx, choice); err != nil {
			return err
		}
	}
	for _, file := range files {
		if file.Wanted && file.Progress >= 1 && isVideoFile(file.Path) && !seenVideo[file.Path] {
			warn(unrecognizedVideoWarning)
			break
		}
	}
	i.warn(ctx, topic.ID, warning)
	return nil
}

func isVideoFile(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".mkv", ".mp4", ".avi", ".m4v", ".mov", ".ts", ".m2ts", ".wmv", ".webm":
		return true
	default:
		return false
	}
}

// Explicit user binding resolves only a title mismatch. Every quality,
// custom-format, duplicate, size, and media rejection remains a hard stop.
func titleMismatchOnly(reason string) bool {
	r := strings.TrimRight(strings.ToLower(strings.TrimSpace(reason)), ".")
	return r == "series title mismatch; automatic import is not possible" ||
		r == "found matching series via grab history, but release title doesnt match series title. automatic import is not possible" ||
		r == "found matching series via grab history, but release title doesn't match series title. automatic import is not possible"
}

// The relative path may include Sonarr's torrent root. Match exactly once,
// allowing only the root prefix to differ across the two APIs.
func completedClientFile(files []domain.ClientFile, relative string) (domain.ClientFile, bool) {
	clean := strings.Trim(strings.ReplaceAll(relative, "\\", "/"), "/")
	if clean == "" || strings.Contains(clean, "../") {
		return domain.ClientFile{}, false
	}
	var found domain.ClientFile
	count := 0
	for _, f := range files {
		name := strings.Trim(strings.ReplaceAll(f.Path, "\\", "/"), "/")
		if name == clean || strings.HasSuffix(name, "/"+clean) {
			found = f
			count++
		}
	}
	return found, count == 1
}
