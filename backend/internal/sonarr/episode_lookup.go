package sonarr

import (
	"context"
	"errors"
	"time"

	"github.com/artyomsv/marauder/backend/internal/crypto"
	"github.com/artyomsv/marauder/backend/internal/db/repo"
	"github.com/artyomsv/marauder/backend/internal/domain"
	"github.com/google/uuid"
)

// EpisodeLookup resolves the durable season link at delivery time. A failed
// Sonarr read is an error, so the scheduler can leave the torrent paused.
type EpisodeLookup struct {
	Schedules interface {
		GetByTopic(context.Context, uuid.UUID) (*repo.SonarrSchedule, error)
		SetWarning(context.Context, uuid.UUID, string) error
	}
	Instances interface {
		Get(context.Context, *crypto.MasterKey, uuid.UUID) (*domain.SonarrInstance, error)
	}
	Master  *crypto.MasterKey
	Timeout time.Duration
}

func (l *EpisodeLookup) Warning(ctx context.Context, topicID uuid.UUID, warning string) {
	_ = l.Schedules.SetWarning(ctx, topicID, warning)
}

func (l *EpisodeLookup) EpisodesForTopic(ctx context.Context, topicID uuid.UUID) (int, []Episode, error) {
	schedule, err := l.Schedules.GetByTopic(ctx, topicID)
	if err != nil {
		return 0, nil, err
	}
	if schedule == nil {
		return 0, nil, errors.New("Sonarr schedule not found")
	}
	inst, err := l.Instances.Get(ctx, l.Master, schedule.InstanceID)
	if err != nil {
		return 0, nil, err
	}
	episodes, err := NewClient(inst.URL, inst.APIKey, l.Timeout).Episodes(ctx, schedule.SeriesID)
	return schedule.SeasonNumber, episodes, err
}
