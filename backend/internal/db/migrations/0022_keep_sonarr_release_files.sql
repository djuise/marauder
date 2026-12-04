-- +goose Up
-- +goose StatementBegin
-- Sonarr-created topics can point at season torrents whose later versions
-- contain files already downloaded. Replace the old torrent registration, but
-- retain its files so the new torrent can recheck and reuse them.
UPDATE topics
SET replace_on_update = true, replace_delete_data = false
WHERE extra->>'source' = 'sonarr';
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- This data change is intentionally irreversible: restoring the old flags
-- would silently re-enable deletion of files on a future update.
SELECT 1;
-- +goose StatementEnd
