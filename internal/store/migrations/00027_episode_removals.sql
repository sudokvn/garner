-- +goose Up
-- An identifier of each file record that changes whenever the record is
-- replaced, even by a file at the same path, so a request to delete an
-- episode's file deletes only the version the user saw. A move keeps it.
-- Records from before get one made from their episode and import time;
-- new ones are random, so the two never meet.
ALTER TABLE episode_files ADD COLUMN revision TEXT NOT NULL DEFAULT '';
UPDATE episode_files SET revision = 'r' || episode_id || '-' || imported_at;

-- A retried deletion must not remove a replacement at the same path.
ALTER TABLE file_changes ADD COLUMN identity TEXT NOT NULL DEFAULT '';

-- Episodes whose file the user deleted with Delete and ignore. The
-- monitor, searching a show's missing episodes and automatic downloads
-- leave them alone until garner records a file for them again, such as
-- after a manual import or taking a file over.
CREATE TABLE ignored_episodes (
    episode_id INTEGER PRIMARY KEY REFERENCES episodes (id) ON DELETE CASCADE,
    ignored_at INTEGER NOT NULL
) STRICT;

-- +goose Down
DROP TABLE ignored_episodes;
ALTER TABLE file_changes DROP COLUMN identity;
ALTER TABLE episode_files DROP COLUMN revision;
