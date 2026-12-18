-- name: MarkImportPending :exec
UPDATE downloads SET import_state = 'pending', import_updated_at = ? WHERE id = ? AND import_state = '';

-- name: UpdateImport :exec
UPDATE downloads SET import_state = ?, import_detail = ?, import_recovery = ?, import_files = ?, import_notes = ?,
    import_updated_at = ?
WHERE id = ?;

-- name: ListDueImports :many
SELECT * FROM downloads WHERE import_state IN ('pending', 'moving', 'scanning') ORDER BY id;

-- name: GetEpisodeFile :one
SELECT f.episode_id, f.path, f.size, f.tier, f.revision, e.series_id
FROM episode_files f JOIN episodes e ON e.id = f.episode_id
WHERE f.episode_id = ?;

-- Every new record gets a new revision, even for a file at the same path.
-- name: UpsertEpisodeFile :exec
INSERT INTO episode_files (episode_id, path, size, tier, download_id, imported_at, revision) VALUES (?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (episode_id) DO UPDATE SET
    path = excluded.path, size = excluded.size, tier = excluded.tier, download_id = excluded.download_id,
    imported_at = excluded.imported_at, revision = excluded.revision;

-- A file garner took over from the library, unless the episode has one.
-- name: InsertTakenFile :execrows
INSERT INTO episode_files (episode_id, path, size, tier, download_id, imported_at, revision) VALUES (?, ?, ?, ?, NULL, ?, ?)
ON CONFLICT (episode_id) DO NOTHING;

-- name: DeleteEpisodeFile :execrows
DELETE FROM episode_files WHERE episode_id = ?;

-- A file garner moved within the library, for every episode it holds.
-- name: MoveEpisodeFile :exec
UPDATE episode_files SET path = sqlc.arg(new_path) WHERE path = sqlc.arg(old_path);

-- The files of a show garner took over from the library, with the
-- episodes each holds.
-- name: ListSeriesTakenFiles :many
SELECT f.episode_id, f.path, f.size, f.tier FROM episode_files f JOIN episodes e ON e.id = f.episode_id
WHERE e.series_id = ? AND f.download_id IS NULL
ORDER BY f.path, f.episode_id;

-- name: CountEpisodeFilesAt :one
SELECT count(*) FROM episode_files WHERE path = ?;

-- IS NOT counts files without a download, those taken over, as well.
-- name: CountOtherEpisodeFilesAt :one
SELECT count(*) FROM episode_files WHERE path = sqlc.arg(path) AND download_id IS NOT sqlc.arg(download_id);

-- name: InsertFileChange :exec
INSERT INTO file_changes (path, new_path, identity) VALUES (?, ?, ?)
ON CONFLICT (path) DO UPDATE SET new_path = excluded.new_path, identity = excluded.identity;

-- name: DeleteFileChange :exec
DELETE FROM file_changes WHERE path = ?;

-- name: ListFileChanges :many
SELECT * FROM file_changes ORDER BY path;

-- name: CountPlannedRemovals :one
SELECT count(*) FROM file_changes WHERE path = ? AND new_path = '';

-- Planned changes that move or remove the file at path, or move another
-- file there.
-- name: CountFileChangesAt :one
SELECT count(*) FROM file_changes WHERE path = sqlc.arg(path) OR new_path = sqlc.arg(path);

-- A show's downloads whose files are in the library but Jellyfin did not
-- confirm them.
-- name: ListSeriesUnverifiedDownloads :many
SELECT d.* FROM downloads d JOIN episodes e ON e.id = d.episode_id
WHERE e.series_id = ? AND d.import_state = 'unverified';

-- An unconfirmed import whose files the user deleted ends: nothing is
-- left for Jellyfin to confirm. Its time stays when it was imported.
-- name: EndUnverifiedImport :exec
UPDATE downloads SET import_state = 'imported', import_detail = ?, import_recovery = ''
WHERE id = ? AND import_state = 'unverified';

-- An unconfirmed import keeps only the files that are still in the
-- library, so retrying it checks those alone.
-- name: SetUnverifiedImportFiles :exec
UPDATE downloads SET import_files = ? WHERE id = ? AND import_state = 'unverified';

-- Downloads of a show that are running, or whose import checks, moves or
-- waits for Jellyfin to confirm the files.
-- name: ListSeriesRunningDownloads :many
SELECT d.* FROM downloads d JOIN episodes e ON e.id = d.episode_id
WHERE e.series_id = ?
    AND (d.state IN ('submitting', 'queued', 'downloading', 'processing') OR d.import_state IN ('pending', 'moving', 'scanning'));
