-- +goose Up
-- +goose StatementBegin
CREATE TABLE sonarr_topic_schedules (
    topic_id UUID PRIMARY KEY REFERENCES topics(id) ON DELETE CASCADE,
    instance_id UUID NOT NULL REFERENCES sonarr_instances(id) ON DELETE CASCADE,
    series_id INTEGER NOT NULL,
    season_number INTEGER NOT NULL,
    first_episode_number INTEGER NOT NULL,
    state TEXT NOT NULL DEFAULT 'pending'
        CHECK (state IN ('pending', 'checking', 'waiting', 'season_complete')),
    next_episode_at TIMESTAMPTZ,
    last_synced_at TIMESTAMPTZ,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_sonarr_topic_schedules_instance ON sonarr_topic_schedules (instance_id);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE sonarr_topic_schedules;
-- +goose StatementEnd
