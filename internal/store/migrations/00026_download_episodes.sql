-- +goose Up
-- Keep the episodes a release holds, as its search matched them, with each
-- download: a JSON array of episode IDs. A pack downloads for one episode
-- yet brings others, which then show its progress. Downloads from before
-- hold only their own episode.
ALTER TABLE downloads ADD COLUMN episodes TEXT NOT NULL DEFAULT '[]';

-- +goose Down
ALTER TABLE downloads DROP COLUMN episodes;
