-- +goose Up
-- A season is a rule, not a snapshot of the episodes known today. Apply
-- it in the show's current default order, the one the Show screen uses.
CREATE TABLE ignored_seasons (
    series_id INTEGER NOT NULL REFERENCES series (id) ON DELETE CASCADE,
    season INTEGER NOT NULL CHECK (season > 0),
    PRIMARY KEY (series_id, season)
) STRICT;

-- Episodes the user chose to follow within an ignored season. Resuming
-- the season removes these exceptions, not individual episode ignores.
CREATE TABLE season_exceptions (
    episode_id INTEGER PRIMARY KEY REFERENCES episodes (id) ON DELETE CASCADE,
    series_id INTEGER NOT NULL,
    season INTEGER NOT NULL,
    FOREIGN KEY (series_id, season) REFERENCES ignored_seasons (series_id, season) ON DELETE CASCADE
) STRICT;

CREATE VIEW episodes_in_ignored_seasons AS
SELECT n.episode_id, n.series_id, n.season
FROM episode_numbers n JOIN series s ON s.id = n.series_id AND s.default_order = n.order_type
JOIN ignored_seasons i ON i.series_id = n.series_id AND i.season = n.season;

CREATE VIEW skipped_episodes AS
SELECT episode_id FROM ignored_episodes
UNION
SELECT e.episode_id FROM episodes_in_ignored_seasons e
LEFT JOIN season_exceptions x ON x.episode_id = e.episode_id AND x.series_id = e.series_id AND x.season = e.season
WHERE x.episode_id IS NULL;

-- +goose Down
DROP VIEW skipped_episodes;
DROP VIEW episodes_in_ignored_seasons;
DROP TABLE season_exceptions;
DROP TABLE ignored_seasons;
