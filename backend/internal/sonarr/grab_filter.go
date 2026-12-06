package sonarr

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// eligibleGrab admits only a current or upcoming season of an ongoing series.
// Unknown metadata is left out of automatic topic creation; API failures are
// returned so the history cursor stays put and the Grab is retried.
func (p *Poller) eligibleGrab(ctx context.Context, instURL, apiKey string, rec HistoryRecord) (bool, error) {
	if rec.EpisodeID <= 0 {
		return false, nil
	}
	client := p.newClient(instURL, apiKey)
	ep, err := client.Episode(ctx, rec.EpisodeID)
	if err != nil {
		return false, fmt.Errorf("resolve grabbed episode %d: %w", rec.EpisodeID, err)
	}
	if ep.SeriesID <= 0 || ep.SeasonNumber <= 0 || (rec.SeriesID > 0 && rec.SeriesID != ep.SeriesID) {
		return false, nil
	}
	series, err := client.SeriesByID(ctx, ep.SeriesID)
	if err != nil {
		return false, fmt.Errorf("resolve grabbed series %d: %w", ep.SeriesID, err)
	}
	if series.ID != ep.SeriesID || (strings.ToLower(series.Status) != "continuing" && strings.ToLower(series.Status) != "upcoming") {
		return false, nil
	}
	episodes, err := client.Episodes(ctx, ep.SeriesID)
	if err != nil {
		return false, fmt.Errorf("resolve episodes for series %d: %w", ep.SeriesID, err)
	}
	current := currentSeason(time.Now().UTC(), episodes)
	return current > 0 && ep.SeasonNumber == current, nil
}

// currentSeason retains a season while it has an episode due today or later.
// A future season does not displace one that is still airing. Once the last
// known episode has aired, the next announced season becomes current.
func currentSeason(now time.Time, episodes []Episode) int {
	today := now.UTC().Truncate(24 * time.Hour)
	active := 0
	next := 0
	for _, ep := range episodes {
		if ep.SeasonNumber <= 0 {
			continue
		}
		day, ok := episodeDay(ep)
		if !ok || day.Before(today) {
			continue
		}
		if day.Equal(today) {
			if ep.SeasonNumber > active {
				active = ep.SeasonNumber
			}
			continue
		}
		if next == 0 || ep.SeasonNumber < next {
			next = ep.SeasonNumber
		}
	}
	if active > 0 {
		return active
	}
	return next
}
