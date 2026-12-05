package repo

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/artyomsv/marauder/backend/internal/domain"
)

// SonarrSchedule is the durable link between a season torrent and Sonarr.
// The topic status remains the user's manual pause switch.
type SonarrSchedule struct {
	TopicID            uuid.UUID  `json:"topic_id"`
	InstanceID         uuid.UUID  `json:"instance_id"`
	SeriesID           int        `json:"series_id"`
	SeasonNumber       int        `json:"season_number"`
	FirstEpisodeNumber int        `json:"first_episode_number"`
	State              string     `json:"state"`
	NextEpisodeAt      *time.Time `json:"next_episode_at"`
	LastSyncedAt       *time.Time `json:"last_synced_at"`
	NextCheckAt        time.Time  `json:"next_check_at"`
	TopicStatus        string     `json:"topic_status"`
	LastWarning        string     `json:"last_warning"`
}

type SonarrSchedules struct{ pool *pgxpool.Pool }

func NewSonarrSchedules(pool *pgxpool.Pool) *SonarrSchedules { return &SonarrSchedules{pool: pool} }

// Bind is idempotent for a season pack with several Grab rows. A later season
// may reuse the same tracker URL and take over the topic's schedule.
func (r *SonarrSchedules) Bind(ctx context.Context, topicID, instanceID uuid.UUID, seriesID, season, episode int) error {
	_, err := r.pool.Exec(ctx, `
WITH bound AS (
 INSERT INTO sonarr_topic_schedules (topic_id, instance_id, series_id, season_number, first_episode_number)
 VALUES ($1,$2,$3,$4,$5)
 ON CONFLICT (topic_id) DO UPDATE SET
  instance_id = EXCLUDED.instance_id,
  series_id = EXCLUDED.series_id,
  season_number = EXCLUDED.season_number,
  first_episode_number = CASE WHEN sonarr_topic_schedules.season_number = EXCLUDED.season_number
    AND sonarr_topic_schedules.series_id = EXCLUDED.series_id AND sonarr_topic_schedules.instance_id = EXCLUDED.instance_id
    THEN LEAST(sonarr_topic_schedules.first_episode_number, EXCLUDED.first_episode_number)
    ELSE EXCLUDED.first_episode_number END,
  state = CASE WHEN sonarr_topic_schedules.season_number = EXCLUDED.season_number
    AND sonarr_topic_schedules.series_id = EXCLUDED.series_id AND sonarr_topic_schedules.instance_id = EXCLUDED.instance_id
    THEN sonarr_topic_schedules.state ELSE 'pending' END,
  next_episode_at = CASE WHEN sonarr_topic_schedules.season_number = EXCLUDED.season_number
    AND sonarr_topic_schedules.series_id = EXCLUDED.series_id AND sonarr_topic_schedules.instance_id = EXCLUDED.instance_id
    THEN sonarr_topic_schedules.next_episode_at ELSE NULL END,
  last_synced_at = CASE WHEN sonarr_topic_schedules.season_number = EXCLUDED.season_number
    AND sonarr_topic_schedules.series_id = EXCLUDED.series_id AND sonarr_topic_schedules.instance_id = EXCLUDED.instance_id
    THEN sonarr_topic_schedules.last_synced_at ELSE NULL END,
  updated_at = now()
 WHERE EXCLUDED.series_id <> sonarr_topic_schedules.series_id
    OR EXCLUDED.season_number >= sonarr_topic_schedules.season_number
 RETURNING topic_id
)
UPDATE topics SET extra = jsonb_set(extra, '{sonarr_linked}', 'true'::jsonb, true),
 next_check_at = CASE WHEN EXISTS (SELECT 1 FROM sonarr_topic_schedules s WHERE s.topic_id=$1)
   THEN next_check_at ELSE '2100-01-01'::timestamptz END
WHERE id IN (SELECT topic_id FROM bound)`, topicID, instanceID, seriesID, season, episode)
	if err != nil {
		return fmt.Errorf("sonarr schedules: bind: %w", err)
	}
	return nil
}

// BindManual permits an explicit move to any season, including an older one.
func (r *SonarrSchedules) BindManual(ctx context.Context, topicID, instanceID uuid.UUID, seriesID, season int) error {
	_, err := r.pool.Exec(ctx, `WITH previous AS MATERIALIZED (
 SELECT instance_id, series_id, season_number FROM sonarr_topic_schedules WHERE topic_id=$1
), bound AS (
 INSERT INTO sonarr_topic_schedules (topic_id, instance_id, series_id, season_number, first_episode_number)
 VALUES ($1,$2,$3,$4,0)
 ON CONFLICT (topic_id) DO UPDATE SET
  instance_id=$2, series_id=$3, season_number=$4, first_episode_number=0,
  state=CASE WHEN sonarr_topic_schedules.instance_id=$2 AND sonarr_topic_schedules.series_id=$3 AND sonarr_topic_schedules.season_number=$4 THEN sonarr_topic_schedules.state ELSE 'pending' END,
  next_episode_at=CASE WHEN sonarr_topic_schedules.instance_id=$2 AND sonarr_topic_schedules.series_id=$3 AND sonarr_topic_schedules.season_number=$4 THEN sonarr_topic_schedules.next_episode_at ELSE NULL END,
  last_warning='', updated_at=now() RETURNING topic_id
) UPDATE topics SET extra=jsonb_set(extra, '{sonarr_linked}', 'true'::jsonb, true),
 next_check_at=CASE WHEN NOT EXISTS (SELECT 1 FROM previous WHERE instance_id=$2 AND series_id=$3 AND season_number=$4)
 THEN '2100-01-01'::timestamptz ELSE next_check_at END
 WHERE id IN (SELECT topic_id FROM bound)`, topicID, instanceID, seriesID, season)
	return err
}

func scanSonarrSchedule(rows pgx.Rows) (SonarrSchedule, error) {
	var s SonarrSchedule
	err := rows.Scan(&s.TopicID, &s.InstanceID, &s.SeriesID, &s.SeasonNumber,
		&s.FirstEpisodeNumber, &s.State, &s.NextEpisodeAt, &s.LastSyncedAt,
		&s.NextCheckAt, &s.TopicStatus, &s.LastWarning)
	return s, err
}

const sonarrScheduleSelect = `s.topic_id, s.instance_id, s.series_id, s.season_number,
 s.first_episode_number, s.state, s.next_episode_at, s.last_synced_at,
 t.next_check_at, t.status, s.last_warning`

func (r *SonarrSchedules) ListByInstance(ctx context.Context, id uuid.UUID) ([]SonarrSchedule, error) {
	return r.list(ctx, `SELECT `+sonarrScheduleSelect+` FROM sonarr_topic_schedules s JOIN topics t ON t.id=s.topic_id WHERE s.instance_id=$1`, id)
}

// ListUnlinkedByUser finds pre-calendar Sonarr topics whose original Grab can
// be recovered from history. Manual topics are never enrolled implicitly.
func (r *SonarrSchedules) ListUnlinkedByUser(ctx context.Context, userID uuid.UUID) ([]*domain.Topic, error) {
	rows, err := r.pool.Query(ctx, `SELECT `+topicColumns+` FROM topics
 WHERE user_id=$1 AND extra->>'source'='sonarr'
 AND NOT EXISTS (SELECT 1 FROM sonarr_topic_schedules s WHERE s.topic_id=topics.id)
 ORDER BY created_at`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*domain.Topic{}
	for rows.Next() {
		topic, err := scanTopic(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, topic)
	}
	return out, rows.Err()
}

// ActivateDue uses the last known calendar date when Sonarr is temporarily
// unavailable. It only activates waiting seasons, never completed ones.
func (r *SonarrSchedules) ActivateDue(ctx context.Context, instanceID uuid.UUID, now time.Time) error {
	_, err := r.pool.Exec(ctx, `
WITH activated AS (
 UPDATE sonarr_topic_schedules SET state='checking', updated_at=now()
 WHERE instance_id=$1 AND state='waiting' AND next_episode_at <= $2
 RETURNING topic_id
)
UPDATE topics SET next_check_at=now() WHERE id IN (SELECT topic_id FROM activated)`, instanceID, now)
	if err != nil {
		return fmt.Errorf("sonarr schedules: activate due: %w", err)
	}
	return nil
}

func (r *SonarrSchedules) ListByUser(ctx context.Context, id uuid.UUID) ([]SonarrSchedule, error) {
	return r.list(ctx, `SELECT `+sonarrScheduleSelect+` FROM sonarr_topic_schedules s JOIN topics t ON t.id=s.topic_id WHERE t.user_id=$1`, id)
}

func (r *SonarrSchedules) GetByTopic(ctx context.Context, id uuid.UUID) (*SonarrSchedule, error) {
	rows, err := r.list(ctx, `SELECT `+sonarrScheduleSelect+` FROM sonarr_topic_schedules s JOIN topics t ON t.id=s.topic_id WHERE s.topic_id=$1`, id)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

// Unbind restores a normal topic's scheduler cadence without touching its
// deliveries. The topic ownership check is part of the write.
func (r *SonarrSchedules) Unbind(ctx context.Context, topicID, userID uuid.UUID) error {
	_, err := r.pool.Exec(ctx, `WITH removed AS (
 DELETE FROM sonarr_topic_schedules WHERE topic_id=$1 AND EXISTS
 (SELECT 1 FROM topics WHERE id=$1 AND user_id=$2) RETURNING topic_id
) UPDATE topics SET extra=extra-'sonarr_linked', next_check_at=now()
WHERE id IN (SELECT topic_id FROM removed)`, topicID, userID)
	return err
}

func (r *SonarrSchedules) SetWarning(ctx context.Context, topicID uuid.UUID, warning string) error {
	_, err := r.pool.Exec(ctx, `UPDATE sonarr_topic_schedules SET last_warning=$2 WHERE topic_id=$1`, topicID, warning)
	return err
}

// ClaimImport prevents duplicate commands while Sonarr handles an earlier
// asynchronous request. A later attempt is allowed if confirmation is still
// absent after the retry interval.
func (r *SonarrSchedules) ClaimImport(ctx context.Context, topicID uuid.UUID, hash, path string, retry time.Duration) (bool, error) {
	ct, err := r.pool.Exec(ctx, `INSERT INTO sonarr_import_attempts (topic_id, infohash, path)
 VALUES ($1,$2,$3) ON CONFLICT (topic_id,infohash,path) DO UPDATE SET attempted_at=now()
 WHERE sonarr_import_attempts.attempted_at <= now()-($4 * interval '1 second')`, topicID, hash, path, int(retry.Seconds()))
	return ct.RowsAffected() > 0, err
}

func (r *SonarrSchedules) ReleaseImport(ctx context.Context, topicID uuid.UUID, hash, path string) error {
	_, err := r.pool.Exec(ctx, `DELETE FROM sonarr_import_attempts WHERE topic_id=$1 AND infohash=$2 AND path=$3`, topicID, hash, path)
	return err
}

func (r *SonarrSchedules) list(ctx context.Context, q string, id uuid.UUID) ([]SonarrSchedule, error) {
	rows, err := r.pool.Query(ctx, q, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SonarrSchedule{}
	for rows.Next() {
		s, err := scanSonarrSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// SetState changes the next topic check only when the schedule actually
// changes. Repeated calendar polls must not invalidate a check in progress.
func (r *SonarrSchedules) SetState(ctx context.Context, topicID uuid.UUID, state string, next *time.Time) error {
	_, err := r.pool.Exec(ctx, `
WITH previous AS MATERIALIZED (
 SELECT state, next_episode_at FROM sonarr_topic_schedules WHERE topic_id=$1
), changed AS (
 UPDATE sonarr_topic_schedules SET state=$2, next_episode_at=$3,
  last_synced_at=now(), updated_at=now() WHERE topic_id=$1 RETURNING topic_id
)
UPDATE topics SET next_check_at = CASE WHEN $2='checking' THEN now()
  WHEN $2='waiting' THEN COALESCE($3, '2100-01-01'::timestamptz)
  ELSE '2100-01-01'::timestamptz END
WHERE id IN (SELECT topic_id FROM changed)
 AND ($2 IS DISTINCT FROM (SELECT state FROM previous)
  OR $3 IS DISTINCT FROM (SELECT next_episode_at FROM previous))`, topicID, state, next)
	if err != nil {
		return fmt.Errorf("sonarr schedules: set state: %w", err)
	}
	return nil
}
