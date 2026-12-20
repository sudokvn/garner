package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sudokvn/garner/internal/api"
	"github.com/sudokvn/garner/internal/store/query"
)

var (
	// ErrFileChanged means the episode's file is no longer the version the
	// request named: garner replaced it meanwhile.
	ErrFileChanged = errors.New("the episode's file changed meanwhile")
	// ErrSharedFile means the episode's file holds other episodes as well,
	// such as a double episode, so deleting it would delete theirs.
	ErrSharedFile = errors.New("the file holds other episodes as well")
	// ErrIgnored means garner did not start a release it chose on its own,
	// because it holds an episode the user ignored.
	ErrIgnored = errors.New("the release holds an episode you chose to ignore; garner downloads it only when you choose the release yourself")
)

// removedUnconfirmed is the detail of an import whose files the user
// deleted before Jellyfin confirmed them.
const removedUnconfirmed = "moved into the library; deleted on request before Jellyfin confirmed it"

// RemoveEpisodeFile drops the record of an episode's file and plans the
// file's removal, which the importer carries out with its subtitle files.
// req must name the record the user saw. With Ignore, the monitor,
// searching the show's missing episodes and automatic downloads leave the
// episode alone until garner records a file for it again; without, it is
// missing like any other.
//
// It checks and changes everything in one transaction. It returns
// ErrNotFound when the episode has no file, ErrFileChanged when the file
// is another version than req names, ErrSharedFile when the file
// holds other episodes too and ErrBusy while a download or an import that
// holds the episode or the file runs or waits for Jellyfin, or garner is
// moving or removing the file.
//
// The episode's downloads stay as history. An import Jellyfin did not
// confirm forgets the deleted file, so retrying it checks only the files
// still in the library, and ends when none is left, so retrying it cannot
// claim the file back. A failed upgrade no longer marks the episode
// failed: it failed while the episode had a file.
func (s *Store) RemoveEpisodeFile(ctx context.Context, episodeID int64, req api.DeleteEpisodeFile) error {
	now := time.Now()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q := s.q.WithTx(tx)
	f, err := q.GetEpisodeFile(ctx, episodeID)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("file of episode %d: %w", episodeID, ErrNotFound)
	}
	if err != nil {
		return err
	}
	if req.Revision == "" || req.Revision != f.Revision {
		return ErrFileChanged
	}
	if n, err := q.CountEpisodeFilesAt(ctx, f.Path); err != nil {
		return err
	} else if n > 1 {
		return ErrSharedFile
	}
	if n, err := q.CountFileChangesAt(ctx, f.Path); err != nil {
		return err
	} else if n > 0 {
		return ErrBusy
	}
	// Waiting for Jellyfin counts too: the import could still confirm the
	// file and call it imported.
	busyRows, err := q.ListSeriesRunningDownloads(ctx, f.SeriesID)
	if err != nil {
		return err
	}
	busy, err := downloadsFromRows(busyRows)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(busy, func(d Download) bool { return holds(d, episodeID, f.Path) }) {
		return ErrBusy
	}

	if _, err := q.DeleteEpisodeFile(ctx, episodeID); err != nil {
		return err
	}
	if err := q.InsertFileChange(ctx, query.InsertFileChangeParams{Path: f.Path, Identity: req.Identity}); err != nil {
		return err
	}
	if req.Ignore {
		err = q.IgnoreEpisode(ctx, query.IgnoreEpisodeParams{EpisodeID: episodeID, IgnoredAt: now.Unix()})
	} else {
		err = q.UnignoreEpisode(ctx, episodeID)
	}
	if err != nil {
		return err
	}
	if err := endUnverified(ctx, q, f.SeriesID, f.Path); err != nil {
		return err
	}
	// The latest download failing, such as an upgrade, did not leave the
	// episode without a file; the user's deletion did. Clearing the
	// warning keeps the failure and its timing, which the monitor's
	// schedule and the choice of releases still count.
	latest, err := q.ListEpisodeDownloads(ctx, episodeID)
	if err != nil {
		return err
	}
	if len(latest) > 0 {
		if _, err := q.AcknowledgeDownload(ctx, query.AcknowledgeDownloadParams{
			ID: latest[0].ID, AcknowledgedAt: sql.NullInt64{Int64: now.Unix(), Valid: true},
		}); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// holds reports whether a running download or import holds the episode or
// the file at path: it runs for the episode, its release holds it, or its
// import places a file for it or at path.
func holds(d Download, episodeID int64, path string) bool {
	if d.EpisodeID == episodeID || slices.Contains(d.Episodes, episodeID) {
		return true
	}
	return slices.ContainsFunc(d.Import.Files, func(f ImportFile) bool {
		return path != "" && f.Target == path || slices.Contains(f.Episodes, episodeID)
	})
}

// endUnverified updates the unconfirmed imports of a show that placed a
// file at path, which the user deleted. One that still has a recorded file
// stays for the user without it, so retrying it checks the rest alone.
// One without ends: there is nothing left for Jellyfin to confirm, and
// retrying it must not claim the file back. Its files stay as history.
func endUnverified(ctx context.Context, q *query.Queries, seriesID int64, path string) error {
	rows, err := q.ListSeriesUnverifiedDownloads(ctx, seriesID)
	if err != nil {
		return err
	}
	downloads, err := downloadsFromRows(rows)
	if err != nil {
		return err
	}
	for _, d := range downloads {
		if !slices.ContainsFunc(d.Import.Files, func(f ImportFile) bool { return f.Target == path }) {
			continue
		}
		left := false
		for _, f := range d.Import.Files {
			if f.Target == "" {
				continue
			}
			n, err := q.CountEpisodeFilesAt(ctx, f.Target)
			if err != nil {
				return err
			}
			left = left || n > 0
		}
		if left {
			kept := slices.DeleteFunc(slices.Clone(d.Import.Files), func(f ImportFile) bool { return f.Target == path })
			files, err := json.Marshal(kept)
			if err != nil {
				return err
			}
			if err := q.SetUnverifiedImportFiles(ctx, query.SetUnverifiedImportFilesParams{ImportFiles: string(files), ID: d.ID}); err != nil {
				return err
			}
			continue
		}
		if err := q.EndUnverifiedImport(ctx, query.EndUnverifiedImportParams{ImportDetail: removedUnconfirmed, ID: d.ID}); err != nil {
			return err
		}
	}
	return nil
}

// IgnoredEpisodes returns the show's ignored episodes.
func (s *Store) IgnoredEpisodes(ctx context.Context, seriesID int64) (map[int64]bool, error) {
	ids, err := s.q.ListSeriesIgnoredEpisodes(ctx, seriesID)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

// EpisodeIgnored reports whether the episode is ignored; false for an
// episode garner does not know.
func (s *Store) EpisodeIgnored(ctx context.Context, episodeID int64) (bool, error) {
	n, err := s.q.CountIgnoredEpisode(ctx, episodeID)
	return n > 0, err
}
