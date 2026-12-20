-- Every episode with its position in its show's default order; season and
-- number are NULL when the episode has none there.
-- name: ListLibraryEpisodes :many
SELECT e.id, e.series_id, e.aired, n.season, n.number
FROM episodes e
JOIN series s ON s.id = e.series_id
LEFT JOIN episode_numbers n ON n.episode_id = e.id AND n.order_type = s.default_order;

-- name: ListEpisodeFiles :many
SELECT episode_id, path, size, tier, revision FROM episode_files;

-- name: ListIgnoredEpisodes :many
SELECT episode_id FROM skipped_episodes;

-- name: ListSeriesIgnoredEpisodes :many
SELECT i.episode_id FROM skipped_episodes i JOIN episodes e ON e.id = i.episode_id WHERE e.series_id = ?;

-- name: CountIgnoredEpisode :one
SELECT count(*) FROM skipped_episodes WHERE episode_id = ?;

-- name: ListIgnoredSeasons :many
SELECT season FROM ignored_seasons WHERE series_id = ? ORDER BY season;

-- name: IgnoreSeason :exec
INSERT INTO ignored_seasons (series_id, season) VALUES (?, ?) ON CONFLICT DO NOTHING;

-- name: UnignoreSeason :execrows
DELETE FROM ignored_seasons WHERE series_id = ? AND season = ?;

-- name: FollowInSeason :exec
INSERT OR REPLACE INTO season_exceptions (episode_id, series_id, season)
SELECT e.episode_id, e.series_id, e.season FROM episodes_in_ignored_seasons e WHERE e.episode_id = ?;

-- name: ClearSeasonException :exec
DELETE FROM season_exceptions WHERE episode_id = ?;

-- name: ListSeasonEpisodes :many
SELECT n.episode_id FROM episode_numbers n JOIN series s ON s.id = n.series_id
WHERE n.series_id = ? AND n.season = ? AND n.order_type = s.default_order;

-- name: IgnoreEpisode :exec
INSERT INTO ignored_episodes (episode_id, ignored_at) VALUES (?, ?)
ON CONFLICT (episode_id) DO UPDATE SET ignored_at = excluded.ignored_at;

-- name: UnignoreEpisode :exec
DELETE FROM ignored_episodes WHERE episode_id = ?;

-- name: CountDownloadsByEpisode :many
SELECT episode_id, count(*) AS attempts FROM downloads GROUP BY episode_id;

-- The latest download of every episode.
-- name: ListLatestDownloads :many
SELECT * FROM downloads WHERE id IN (SELECT max(id) FROM downloads GROUP BY episode_id);

-- name: ListSearchOutcomes :many
SELECT episode_id, searched_at, outcome, summary, next_retry_at FROM searches;

-- name: ListSeriesFileTiers :many
SELECT f.episode_id, f.tier FROM episode_files f JOIN episodes e ON e.id = f.episode_id WHERE e.series_id = ?;

-- The download each of a show's imported files came from: whether the
-- user chose it by hand, and its import's files with their checks. Files
-- garner took over have no download.
-- name: ListSeriesFileDownloads :many
SELECT f.episode_id, d.manual, d.import_files
FROM episode_files f
JOIN episodes e ON e.id = f.episode_id
JOIN downloads d ON d.id = f.download_id
WHERE e.series_id = ?;

-- name: ListSeriesFiles :many
SELECT f.path, f.size FROM episode_files f JOIN episodes e ON e.id = f.episode_id WHERE e.series_id = ?;

-- Downloads of a show that are running or whose files are being moved.
-- name: ListSeriesBusyDownloads :many
SELECT d.* FROM downloads d JOIN episodes e ON e.id = d.episode_id
WHERE e.series_id = ?
    AND (d.state IN ('submitting', 'queued', 'downloading', 'processing') OR d.import_state IN ('pending', 'moving'));

-- A changed mode counts from now: new episodes are those airing from now on.
-- name: SetSeriesMonitor :execrows
UPDATE series SET
    monitor_since = CASE WHEN monitor = sqlc.arg(monitor) THEN monitor_since ELSE sqlc.arg(since) END,
    monitor = sqlc.arg(monitor)
WHERE id = sqlc.arg(id);

-- name: SaveMonitorSearch :exec
INSERT INTO monitor_searches (episode_id, searched_at, outcome) VALUES (?, ?, ?)
ON CONFLICT (episode_id) DO UPDATE SET searched_at = excluded.searched_at, outcome = excluded.outcome;

-- name: ListMonitorSearches :many
SELECT episode_id, searched_at, outcome FROM monitor_searches;

-- name: ClearSeriesMonitorSearches :exec
DELETE FROM monitor_searches WHERE episode_id IN (SELECT id FROM episodes WHERE series_id = ?);

-- name: DeleteSeries :execrows
DELETE FROM series WHERE id = ?;

-- Search results of a show's episodes, except those a running download
-- may still need to pick a replacement.
-- name: ClearSeriesSearches :exec
DELETE FROM searches
WHERE episode_id IN (SELECT id FROM episodes WHERE series_id = ?)
    AND episode_id NOT IN (SELECT episode_id FROM downloads WHERE state IN ('submitting', 'queued', 'downloading', 'processing'));

-- name: CountSeriesBusyDownloads :one
SELECT count(*) FROM downloads d JOIN episodes e ON e.id = d.episode_id
WHERE e.series_id = ?
    AND (d.state IN ('submitting', 'queued', 'downloading', 'processing') OR d.import_state IN ('pending', 'moving'));
