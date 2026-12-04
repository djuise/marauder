package sonarr

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/artyomsv/marauder/backend/internal/domain"
	"github.com/artyomsv/marauder/backend/internal/plugins/registry"
	"github.com/artyomsv/marauder/backend/internal/topics"
)

// backfillOldTopics links Sonarr topics created before schedule storage was
// introduced. Their creation timestamps bound the history request. A complete
// no-match scan is retried after six hours; API and DB failures retry next tick.
func (p *Poller) backfillOldTopics(ctx context.Context, inst domain.SonarrInstance) {
	if p.backfillAttempt == nil {
		p.backfillAttempt = map[uuid.UUID]time.Time{}
	}
	if last := p.backfillAttempt[inst.ID]; !last.IsZero() && time.Since(last) < 6*time.Hour {
		return
	}
	ownerID, ok := p.resolveOwner(ctx, inst)
	if !ok {
		return
	}
	unlinked, err := p.schedules.ListUnlinkedByUser(ctx, ownerID)
	if err != nil {
		p.log.Warn().Err(err).Msg("list unlinked sonarr topics failed")
		return
	}
	if len(unlinked) == 0 {
		return
	}
	byURL := make(map[string]*domain.Topic, len(unlinked))
	earliest := unlinked[0].CreatedAt
	for _, topic := range unlinked {
		byURL[topic.URL] = topic
		if topic.CreatedAt.Before(earliest) {
			earliest = topic.CreatedAt
		}
	}
	if earliest.IsZero() {
		earliest = time.Now().UTC().Add(-365 * 24 * time.Hour)
	}
	client := p.newClient(inst.URL, inst.APIKey)
	records, err := client.GrabHistorySince(ctx, earliest.Add(-24*time.Hour))
	if err != nil {
		p.log.Warn().Err(err).Str("instance", inst.Name).Msg("backfill sonarr history failed")
		return
	}
	latest := map[string]HistoryRecord{}
	groups := map[string][]HistoryRecord{}
	for _, rec := range records {
		if rec.EpisodeID <= 0 || rec.Data.NzbInfoURL == "" {
			continue
		}
		tracker := registry.FindTrackerForURL(rec.Data.NzbInfoURL)
		if tracker == nil {
			continue
		}
		url := topics.CanonicalTopicURL(tracker, rec.Data.NzbInfoURL)
		if byURL[url] == nil {
			continue
		}
		groups[url] = append(groups[url], rec)
		current, exists := latest[url]
		if !exists || rec.Date.After(current.Date) || (rec.Date.Equal(current.Date) && rec.ID > current.ID) {
			latest[url] = rec
		}
	}
	for url, rec := range latest {
		for _, candidate := range groups[url] {
			if !candidate.Date.UTC().Truncate(24 * time.Hour).Equal(rec.Date.UTC().Truncate(24 * time.Hour)) {
				continue
			}
			if candidate.Date.Before(rec.Date) || (candidate.Date.Equal(rec.Date) && candidate.ID < rec.ID) {
				rec.EpisodeID = candidate.EpisodeID
				rec.Date = candidate.Date
				rec.ID = candidate.ID
			}
		}
		if err := p.bindSchedule(ctx, inst, byURL[url], rec); err != nil {
			p.log.Warn().Err(err).Str("url", url).Msg("backfill sonarr topic schedule failed")
			return
		}
	}
	p.backfillAttempt[inst.ID] = time.Now()
}
