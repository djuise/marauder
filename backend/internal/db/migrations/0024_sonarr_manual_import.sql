-- +goose Up
-- +goose StatementBegin
ALTER TABLE sonarr_topic_schedules ADD COLUMN last_warning TEXT NOT NULL DEFAULT '';
CREATE TABLE sonarr_import_attempts (
    topic_id UUID NOT NULL REFERENCES sonarr_topic_schedules(topic_id) ON DELETE CASCADE,
    infohash TEXT NOT NULL,
    path TEXT NOT NULL,
    attempted_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (topic_id, infohash, path)
);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE sonarr_import_attempts;
ALTER TABLE sonarr_topic_schedules DROP COLUMN last_warning;
-- +goose StatementEnd
