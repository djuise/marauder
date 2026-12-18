package sonarr

import (
	"context"
	"github.com/google/uuid"
	"time"

	"github.com/artyomsv/marauder/backend/internal/db/repo"
	"github.com/artyomsv/marauder/backend/internal/domain"
)

const calendarHorizon = 180 * 24 * time.Hour

// syncCalendar runs independently of Grab polling: a failed history request
// cannot stop confirmation of an already-linked episode import. The calendar
// is fetched on every instance tick, including after a season completes.
func (p *Poller) syncCalendar(ctx context.Context, inst domain.SonarrInstance) {
	now := time.Now().UTC()
	if err := p.schedules.ActivateDue(ctx, inst.ID, now); err != nil {
		p.log.Warn().Err(err).Str("instance", inst.Name).Msg("activate due sonarr episodes failed")
		return
	}
	schedules, err := p.schedules.ListByInstance(ctx, inst.ID)
	if err != nil {
		p.log.Warn().Err(err).Str("instance", inst.Name).Msg("list sonarr schedules failed")
		return
	}
	client := p.newClient(inst.URL, inst.APIKey)
	calendar, err := client.Calendar(ctx, now.Add(-7*24*time.Hour), now.Add(calendarHorizon))
	if err != nil {
		p.log.Warn().Err(err).Str("instance", inst.Name).Msg("sonarr calendar sync failed; schedules unchanged")
		return
	}
	byID := make(map[int]Episode, len(calendar))
	for _, ep := range calendar {
		byID[ep.ID] = ep
	}
	bySeries := map[int][]Episode{}
	failed := map[int]bool{}
	for _, schedule := range schedules {
		episodes, ok := bySeries[schedule.SeriesID]
		if !ok && !failed[schedule.SeriesID] {
			episodes, err = client.Episodes(ctx, schedule.SeriesID)
			if err != nil {
				failed[schedule.SeriesID] = true
				p.log.Warn().Err(err).Int("series_id", schedule.SeriesID).Msg("sonarr episode sync failed; schedule unchanged")
				continue
			}
			for i := range episodes {
				if current, present := byID[episodes[i].ID]; present {
					episodes[i].AirDate = current.AirDate
					episodes[i].AirDateUTC = current.AirDateUTC
				}
			}
			bySeries[schedule.SeriesID] = episodes
		}
		if failed[schedule.SeriesID] {
			continue
		}
		state, next := planSeason(now, schedule, episodes)
		if err := p.schedules.SetState(ctx, schedule.TopicID, state, next); err != nil {
			p.log.Warn().Err(err).Str("topic_id", schedule.TopicID.String()).Msg("persist sonarr schedule failed")
			continue
		}
		if state != "checking" && !needsManualVideoReview(schedule.LastWarning) {
			if warnings, ok := p.schedules.(interface {
				SetWarning(context.Context, uuid.UUID, string) error
			}); ok {
				_ = warnings.SetWarning(ctx, schedule.TopicID, "")
			}
		}
		if state == "checking" && p.importer != nil {
			schedule.State = state
			if err := p.importer.Try(ctx, inst, schedule, episodes); err != nil {
				p.log.Warn().Err(err).Str("topic_id", schedule.TopicID.String()).Msg("sonarr manual import attempt failed")
				if warnings, ok := p.schedules.(interface {
					SetWarning(context.Context, uuid.UUID, string) error
				}); ok {
					_ = warnings.SetWarning(ctx, schedule.TopicID, "Sonarr import is temporarily unavailable; Marauder will retry. Check Sonarr and qBittorrent connectivity.")
				}
			}
		}
	}
}

// planSeason keeps checking while any already-aired episode lacks an imported
// file. Several episodes on one date are therefore one check window that
// closes only when all of them have a Sonarr episodeFileId.
func planSeason(now time.Time, schedule repo.SonarrSchedule, episodes []Episode) (string, *time.Time) {
	today := now.UTC().Truncate(24 * time.Hour)
	var due, future *time.Time
	unknown := false
	seen := false
	for _, ep := range episodes {
		if ep.SeasonNumber != schedule.SeasonNumber || ep.EpisodeNumber < schedule.FirstEpisodeNumber {
			continue
		}
		seen = true
		if ep.HasFile && ep.EpisodeFileID > 0 {
			continue
		}
		day, ok := episodeDay(ep)
		if !ok {
			unknown = true
			continue
		}
		if !day.After(today) {
			if due == nil || day.Before(*due) {
				copy := day
				due = &copy
			}
		} else if future == nil || day.Before(*future) {
			copy := day
			future = &copy
		}
	}
	if due != nil {
		return "checking", due
	}
	if future != nil {
		return "waiting", future
	}
	if unknown || !seen {
		// A transiently empty/incomplete episode list is not proof that an
		// airing episode was imported. Preserve an active check window.
		if schedule.State == "checking" {
			return "checking", schedule.NextEpisodeAt
		}
		return "pending", nil
	}
	// Keep the next season's date visible without checking the completed
	// season torrent. A new Sonarr Grab can later rebind the URL to that season.
	var nextSeason *time.Time
	for _, ep := range episodes {
		if ep.SeasonNumber <= schedule.SeasonNumber || (ep.HasFile && ep.EpisodeFileID > 0) {
			continue
		}
		day, ok := episodeDay(ep)
		if !ok || day.Before(today) {
			continue
		}
		if nextSeason == nil || day.Before(*nextSeason) {
			copy := day
			nextSeason = &copy
		}
	}
	return "season_complete", nextSeason
}

func episodeDay(ep Episode) (time.Time, bool) {
	if ep.AirDate != "" {
		day, err := time.Parse("2006-01-02", ep.AirDate)
		if err == nil {
			return day.UTC(), true
		}
	}
	if ep.AirDateUTC != nil {
		return ep.AirDateUTC.UTC().Truncate(24 * time.Hour), true
	}
	return time.Time{}, false
}
