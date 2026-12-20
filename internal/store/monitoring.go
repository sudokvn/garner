package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/sudokvn/garner/internal/api"
	"github.com/sudokvn/garner/internal/store/query"
)

// IgnoredSeasons lists the season rules, even when individual episodes
// have been set to follow the show again.
func (s *Store) IgnoredSeasons(ctx context.Context, seriesID int64) ([]int64, error) {
	return s.q.ListIgnoredSeasons(ctx, seriesID)
}

// SetMonitoring changes one episode or season without changing the show's
// mode or its cut-off date. A season rule covers future episodes too. An
// episode ignored separately stays ignored when its season resumes.
func (s *Store) SetMonitoring(ctx context.Context, seriesID int64, c api.MonitorChoice, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q := s.q.WithTx(tx)
	ids := []int64{c.EpisodeID}
	if c.EpisodeID != 0 {
		owner, err := q.SeriesOfEpisode(ctx, c.EpisodeID)
		if errors.Is(err, sql.ErrNoRows) || err == nil && owner != seriesID {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
	} else {
		ids, err = q.ListSeasonEpisodes(ctx, query.ListSeasonEpisodesParams{SeriesID: seriesID, Season: c.Season})
		if err != nil {
			return err
		}
		if len(ids) == 0 && c.Mode == api.MonitorIgnore {
			return ErrNotFound
		}
	}
	// Never cancel a job or turn a move already under way into a failed
	// import. StartDownload checks the other direction in its transaction.
	if c.Mode == api.MonitorIgnore {
		rows, err := q.ListSeriesRunningDownloads(ctx, seriesID)
		if err != nil {
			return err
		}
		busy, err := downloadsFromRows(rows)
		if err != nil {
			return err
		}
		for _, d := range busy {
			for _, id := range ids {
				if holds(d, id, "") {
					return ErrBusy
				}
			}
		}
	}
	switch {
	case c.Season > 0 && c.Mode == api.MonitorIgnore:
		err = q.IgnoreSeason(ctx, query.IgnoreSeasonParams{SeriesID: seriesID, Season: c.Season})
	case c.Season > 0:
		// A refresh can leave an existing rule with no episodes.
		var removed int64
		removed, err = q.UnignoreSeason(ctx, query.UnignoreSeasonParams{SeriesID: seriesID, Season: c.Season})
		if err == nil && removed == 0 && len(ids) == 0 {
			return ErrNotFound
		}
	case c.Mode == api.MonitorFollow:
		if err = q.UnignoreEpisode(ctx, c.EpisodeID); err == nil {
			err = q.FollowInSeason(ctx, c.EpisodeID)
		}
	default:
		// Removing an exception may already put the episode back under
		// its season's rule. Don't turn that into a permanent ignore.
		if err := q.ClearSeasonException(ctx, c.EpisodeID); err != nil {
			return err
		}
		if n, err := q.CountIgnoredEpisode(ctx, c.EpisodeID); err != nil {
			return err
		} else if n == 0 {
			if err := q.IgnoreEpisode(ctx, query.IgnoreEpisodeParams{EpisodeID: c.EpisodeID, IgnoredAt: now.Unix()}); err != nil {
				return err
			}
		}
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}
