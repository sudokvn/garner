package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/sudokvn/garner/internal/api"
	"github.com/sudokvn/garner/internal/store/query"
)

var (
	ErrDownloadRunning = errors.New("a download for this episode is already running")
	// ErrCancelled means the download was cancelled; it changes no more.
	ErrCancelled  = errors.New("the download was cancelled")
	ErrNotRunning = errors.New("the download is no longer running")
	// ErrCannotAcknowledge means the attempt was superseded, is not a
	// failure, or has an import problem that must stay actionable.
	ErrCannotAcknowledge = errors.New("only the latest failed download can be cleared; import problems must be fixed or retried")
)

// StartDownload records a download before SABnzbd is asked, refusing a
// second running download for the same episode. It refuses a release
// garner chose on its own, one not Manual, with ErrIgnored when its
// episode or another it holds is ignored.
func (s *Store) StartDownload(ctx context.Context, d Download, now time.Time) (Download, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Download{}, err
	}
	defer tx.Rollback()
	q := s.q.WithTx(tx)
	n, err := q.CountActiveDownloads(ctx, d.EpisodeID)
	if err != nil {
		return Download{}, err
	}
	if n > 0 {
		return Download{}, ErrDownloadRunning
	}
	if !d.Manual {
		for _, id := range append([]int64{d.EpisodeID}, d.Episodes...) {
			if n, err := q.CountIgnoredEpisode(ctx, id); err != nil {
				return Download{}, err
			} else if n > 0 {
				return Download{}, ErrIgnored
			}
		}
	}
	if d.Reasons == nil {
		d.Reasons = []string{}
	}
	d.Replaces, err = q.GetEpisodeFileTier(ctx, d.EpisodeID)
	if errors.Is(err, sql.ErrNoRows) {
		d.Replaces, err = "", nil
	}
	if err != nil {
		return Download{}, err
	}
	if d.Episodes == nil {
		d.Episodes = []int64{}
	}
	reasons, _ := json.Marshal(d.Reasons)
	episodes, _ := json.Marshal(d.Episodes)
	id, err := q.InsertDownload(ctx, query.InsertDownloadParams{
		EpisodeID: d.EpisodeID, Title: d.Title, Indexer: d.Indexer, Link: d.Link, Posting: d.Posting, Size: d.Size, Verdict: string(d.Verdict),
		Tier: d.Tier, Reasons: string(reasons), Decisive: int64(d.Decisive), Manual: boolInt(d.Manual),
		Replaces: d.Replaces, SearchSeason: int64(d.SearchSeason), Episodes: string(episodes), CreatedAt: now.Unix(), UpdatedAt: now.Unix(),
	})
	if err != nil {
		return Download{}, fmt.Errorf("record download: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Download{}, err
	}
	return s.GetDownload(ctx, id)
}

// UpdateDownload saves a download's progress and outcome. It returns
// ErrCancelled, and saves nothing, when the download was cancelled or
// deleted meanwhile.
func (s *Store) UpdateDownload(ctx context.Context, d Download, now time.Time) error {
	stages, _ := json.Marshal(d.Stages)
	n, err := s.q.UpdateDownload(ctx, query.UpdateDownloadParams{
		State: string(d.State), Detail: d.Detail, JobID: nullString(d.JobID), Progress: d.Progress, TimeLeft: d.TimeLeft,
		Storage: d.Storage, Failure: d.Failure, FailureSummary: d.FailureSummary, Retryable: boolInt(d.Retryable), Stages: string(stages),
		UpdatedAt: now.Unix(), ID: d.ID,
	})
	if err == nil && n == 0 {
		return ErrCancelled
	}
	return err
}

// StopReplacing records why garner tried no other release after a failed
// download.
func (s *Store) StopReplacing(ctx context.Context, id int64, why string) error {
	return s.q.SetDownloadStopped(ctx, query.SetDownloadStoppedParams{Stopped: why, ID: id})
}

// CancelDownload marks a running download cancelled. It returns
// ErrNotRunning when the download has ended meanwhile.
func (s *Store) CancelDownload(ctx context.Context, id int64, reason string, now time.Time) (Download, error) {
	n, err := s.q.CancelDownload(ctx, query.CancelDownloadParams{Failure: reason, UpdatedAt: now.Unix(), ID: id})
	if err != nil {
		return Download{}, err
	}
	if n == 0 {
		return Download{}, ErrNotRunning
	}
	return s.GetDownload(ctx, id)
}

// AcknowledgeDownload clears only the latest failed attempt's warning. It
// leaves its state, evidence, timestamps and failed-release exclusion alone.
func (s *Store) AcknowledgeDownload(ctx context.Context, id int64, now time.Time) (Download, error) {
	n, err := s.q.AcknowledgeDownload(ctx, query.AcknowledgeDownloadParams{ID: id, AcknowledgedAt: sql.NullInt64{Int64: now.Unix(), Valid: true}})
	if err != nil {
		return Download{}, err
	}
	d, err := s.GetDownload(ctx, id)
	if err != nil {
		return Download{}, err
	}
	if n == 0 {
		return Download{}, ErrCannotAcknowledge
	}
	return d, nil
}

// EpisodeDownloads lists an episode's downloads, newest first.
func (s *Store) EpisodeDownloads(ctx context.Context, episodeID int64) ([]Download, error) {
	rows, err := s.q.ListEpisodeDownloads(ctx, episodeID)
	if err != nil {
		return nil, err
	}
	return downloadsFromRows(rows)
}

func (s *Store) GetDownload(ctx context.Context, id int64) (Download, error) {
	row, err := s.q.GetDownload(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return Download{}, fmt.Errorf("download %d: %w", id, ErrNotFound)
	}
	if err != nil {
		return Download{}, err
	}
	return downloadFromRow(row)
}

func (s *Store) ActiveDownloads(ctx context.Context) ([]Download, error) {
	rows, err := s.q.ListActiveDownloads(ctx)
	if err != nil {
		return nil, err
	}
	return downloadsFromRows(rows)
}

// Downloads lists running downloads first, then the most recent.
func (s *Store) Downloads(ctx context.Context, limit int) ([]Download, error) {
	rows, err := s.q.ListDownloads(ctx, int64(limit))
	if err != nil {
		return nil, err
	}
	return downloadsFromRows(rows)
}

// Activity lists each episode's latest download that runs, waits for the
// user (an import that failed or was not confirmed), or ended since since;
// newest first. Each comes with the attempts of its run that the file
// check rejected, and all of them with their attempt numbers.
func (s *Store) Activity(ctx context.Context, since time.Time) ([]ActivityItem, error) {
	rows, err := s.q.ListActivity(ctx, since.Unix())
	if err != nil {
		return nil, err
	}
	out := make([]ActivityItem, 0, len(rows))
	for _, r := range rows {
		d, err := downloadFromRow(r.Download)
		if err != nil {
			return nil, err
		}
		earlier, err := s.EpisodeDownloads(ctx, d.EpisodeID)
		if err != nil {
			return nil, err
		}
		numberAttempts(&d, earlier)
		out = append(out, ActivityItem{Download: d, Rejected: rejectedInRun(d, earlier), SeriesID: r.SeriesID, SeriesName: r.SeriesName,
			SeriesNameEng: r.SeriesNameEng.String, Season: int(r.Season.Int64), Number: int(r.Number.Int64)})
	}
	return out, nil
}

// numberAttempts numbers an episode's downloads, newest first, by their
// place among all of them, and d, one of them, as they number it.
func numberAttempts(d *Download, downloads []Download) {
	for i := range downloads {
		downloads[i].Attempt = len(downloads) - i
		if downloads[i].ID == d.ID {
			d.Attempt = downloads[i].Attempt
		}
	}
}

// replaceWithin bounds the time between a failure and the replacement
// garner starts for it; it starts it right away.
const replaceWithin = time.Minute

// rejectedInRun lists, newest first, the attempts before d in d's run that
// the file check rejected; downloads are the episode's, newest first.
func rejectedInRun(d Download, downloads []Download) []Download {
	var out []Download
	next := d
	for _, prev := range downloads {
		if prev.ID >= d.ID {
			continue
		}
		if !replaced(prev, next) {
			break
		}
		if prev.Import.State == ImportRejected {
			out = append(out, prev)
		}
		next = prev
	}
	return out
}

// replaced reports whether garner started next to replace the failed
// download prev: prev may be replaced and garner did not stop, and next
// keeps prev's choice by hand and search, started when prev failed. A
// download the user or the monitor started later is not a replacement.
func replaced(prev, next Download) bool {
	gap := next.Created.Sub(prev.Updated)
	return prev.State == Failed && prev.Retryable && prev.Stopped == "" &&
		next.Manual == prev.Manual && next.SearchSeason == prev.SearchSeason &&
		gap >= -replaceWithin && gap <= replaceWithin
}

// Rejections counts the downloads the file check rejected, as of now.
func (s *Store) Rejections(ctx context.Context, now time.Time) (api.Rejections, error) {
	rows, err := s.q.ListRejectedDownloads(ctx)
	if err != nil {
		return api.Rejections{}, err
	}
	out := api.Rejections{Kinds: map[api.ProblemKind]int{}}
	weekAgo := now.AddDate(0, 0, -7).Unix()
	type episode struct {
		lastRejected   int64
		hasFile        bool
		fileDownloadID int64
	}
	episodes := map[int64]*episode{}
	for _, r := range rows {
		d := Download{ID: r.ID, EpisodeID: r.EpisodeID, Import: Import{State: ImportRejected}}
		if err := json.Unmarshal([]byte(r.ImportFiles), &d.Import.Files); err != nil {
			return api.Rejections{}, fmt.Errorf("download %d import files: %w", r.ID, err)
		}
		out.Total++
		if r.ImportUpdatedAt >= weekAgo {
			out.LastWeek++
		}
		if at := time.Unix(r.ImportUpdatedAt, 0); out.Oldest.IsZero() || at.Before(out.Oldest) {
			out.Oldest = at
		}
		for _, k := range d.RejectedFor() {
			out.Kinds[k]++
		}
		e := episodes[r.EpisodeID]
		if e == nil {
			e = &episode{hasFile: r.FileEpisodeID.Valid, fileDownloadID: r.FileDownloadID.Int64}
			episodes[r.EpisodeID] = e
		}
		e.lastRejected = max(e.lastRejected, r.ID)
	}
	out.Episodes = len(episodes)
	for _, e := range episodes {
		switch {
		case !e.hasFile:
			out.Missing++
		case e.fileDownloadID > e.lastRejected:
			out.Imported++
		}
	}
	return out, nil
}

func (s *Store) FailedSince(ctx context.Context, episodeID int64, t time.Time) (int, error) {
	n, err := s.q.CountFailedDownloadsSince(ctx, query.CountFailedDownloadsSinceParams{EpisodeID: episodeID, CreatedAt: t.Unix()})
	return int(n), err
}

// CandidateLinks lists the candidates of an episode's latest search, best
// first, with their download links filled in.
func (s *Store) CandidateLinks(ctx context.Context, episodeID int64) ([]Candidate, error) {
	rows, err := s.q.ListCandidateLinks(ctx, episodeID)
	if err != nil {
		return nil, err
	}
	out := make([]Candidate, len(rows))
	for i, r := range rows {
		out[i] = Candidate{ID: r.ID, Title: r.Title, Indexer: r.Indexer, Link: r.Link, Posting: r.Posting, Size: r.Size, Verdict: api.Verdict(r.Verdict),
			Tier: r.Tier, Decisive: int(r.Decisive)}
		if err := json.Unmarshal([]byte(r.Reasons), &out[i].Reasons); err != nil {
			return nil, fmt.Errorf("candidate %d reasons: %w", r.ID, err)
		}
		if err := json.Unmarshal([]byte(r.Episodes), &out[i].Episodes); err != nil {
			return nil, fmt.Errorf("candidate %d episodes: %w", r.ID, err)
		}
	}
	return out, nil
}

// DownloadSearch loads the latest results in the scope that started an
// attempt, with links for replacement selection. A newer search replaces
// its own result set, never the other scope's.
func (s *Store) DownloadSearch(ctx context.Context, d Download) (Search, error) {
	if d.SearchSeason == 0 {
		sr, err := s.LoadSearch(ctx, d.EpisodeID)
		if err != nil {
			return Search{}, err
		}
		sr.Candidates, err = s.CandidateLinks(ctx, d.EpisodeID)
		return sr, err
	}
	seriesID, err := s.SeriesOfEpisode(ctx, d.EpisodeID)
	if err != nil {
		return Search{}, err
	}
	row, err := s.q.GetSeasonSearch(ctx, query.GetSeasonSearchParams{SeriesID: seriesID, Season: int64(d.SearchSeason)})
	if errors.Is(err, sql.ErrNoRows) {
		return Search{}, fmt.Errorf("search for season %d: %w", d.SearchSeason, ErrNotFound)
	}
	if err != nil {
		return Search{}, err
	}
	// Bind the candidates to this search, not to a search refreshed while
	// these queries run: the retry budget must use the same search's time.
	rows, err := s.q.ListSeasonCandidateLinks(ctx, query.ListSeasonCandidateLinksParams{SearchID: row.ID, EpisodeID: d.EpisodeID})
	if err != nil {
		return Search{}, err
	}
	sr := Search{Season: d.SearchSeason, Searched: time.Unix(row.SearchedAt, 0), Candidates: make([]Candidate, 0, len(rows))}
	for _, r := range rows {
		c := Candidate{ID: r.ID, Title: r.Title, Indexer: r.Indexer, Link: r.Link, Posting: r.Posting, Size: r.Size, Verdict: api.Verdict(r.Verdict),
			Tier: r.Tier, SearchSeason: d.SearchSeason, Decisive: int(r.Decisive)}
		if err := json.Unmarshal([]byte(r.Reasons), &c.Reasons); err != nil {
			return Search{}, fmt.Errorf("season candidate %d reasons: %w", r.ID, err)
		}
		if err := json.Unmarshal([]byte(r.Episodes), &c.Episodes); err != nil {
			return Search{}, fmt.Errorf("season candidate %d episodes: %w", r.ID, err)
		}
		sr.Candidates = append(sr.Candidates, c)
	}
	return sr, nil
}

// CandidateLink returns a candidate with its download link and the episode
// it was found for.
func (s *Store) CandidateLink(ctx context.Context, id int64) (Candidate, int64, error) {
	r, err := s.q.GetCandidateLink(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return Candidate{}, 0, fmt.Errorf("candidate %d: %w", id, ErrNotFound)
	}
	if err != nil {
		return Candidate{}, 0, err
	}
	c := Candidate{ID: r.ID, Title: r.Title, Indexer: r.Indexer, Link: r.Link, Posting: r.Posting, Size: r.Size, Verdict: api.Verdict(r.Verdict),
		Tier: r.Tier, Decisive: int(r.Decisive)}
	if err := json.Unmarshal([]byte(r.Reasons), &c.Reasons); err != nil {
		return Candidate{}, 0, fmt.Errorf("candidate %d reasons: %w", r.ID, err)
	}
	if err := json.Unmarshal([]byte(r.Episodes), &c.Episodes); err != nil {
		return Candidate{}, 0, fmt.Errorf("candidate %d episodes: %w", r.ID, err)
	}
	return c, r.EpisodeID, nil
}

func downloadsFromRows(rows []query.Download) ([]Download, error) {
	out := make([]Download, 0, len(rows))
	for _, r := range rows {
		d, err := downloadFromRow(r)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

func downloadFromRow(r query.Download) (Download, error) {
	d := Download{
		ID: r.ID, EpisodeID: r.EpisodeID, SearchSeason: int(r.SearchSeason), Title: r.Title, Indexer: r.Indexer, Link: r.Link,
		Posting: r.Posting, Size: r.Size,
		Verdict: api.Verdict(r.Verdict), Tier: r.Tier, Decisive: int(r.Decisive), Manual: r.Manual != 0, Replaces: r.Replaces, State: api.DownloadState(r.State), Detail: r.Detail, JobID: r.JobID.String,
		Progress: r.Progress, TimeLeft: r.TimeLeft, Storage: r.Storage, Failure: r.Failure, FailureSummary: r.FailureSummary,
		Retryable: r.Retryable != 0, Stopped: r.Stopped,
		Created: time.Unix(r.CreatedAt, 0), Updated: time.Unix(r.UpdatedAt, 0),
	}
	if r.AcknowledgedAt.Valid {
		d.Acknowledged = time.Unix(r.AcknowledgedAt.Int64, 0)
	}
	if err := json.Unmarshal([]byte(r.Stages), &d.Stages); err != nil {
		return d, fmt.Errorf("download %d stages: %w", r.ID, err)
	}
	if d.Stages == nil {
		d.Stages = []Stage{}
	}
	if err := json.Unmarshal([]byte(r.Reasons), &d.Reasons); err != nil {
		return d, fmt.Errorf("download %d reasons: %w", r.ID, err)
	}
	if err := json.Unmarshal([]byte(r.Episodes), &d.Episodes); err != nil {
		return d, fmt.Errorf("download %d episodes: %w", r.ID, err)
	}
	d.Import = Import{State: api.ImportState(r.ImportState), Detail: r.ImportDetail, Recovery: r.ImportRecovery, Files: []ImportFile{}, Notes: []string{}}
	if r.ImportUpdatedAt > 0 {
		d.Import.Updated = time.Unix(r.ImportUpdatedAt, 0)
	}
	if err := json.Unmarshal([]byte(r.ImportFiles), &d.Import.Files); err != nil {
		return d, fmt.Errorf("download %d import files: %w", r.ID, err)
	}
	if err := json.Unmarshal([]byte(r.ImportNotes), &d.Import.Notes); err != nil {
		return d, fmt.Errorf("download %d import notes: %w", r.ID, err)
	}
	return d, nil
}

// JobTaken reports whether a download other than downloadID holds
// SABnzbd's job jobID.
func (s *Store) JobTaken(ctx context.Context, jobID string, downloadID int64) (bool, error) {
	n, err := s.q.CountOtherDownloadsWithJob(ctx, query.CountOtherDownloadsWithJobParams{JobID: sql.NullString{String: jobID, Valid: true}, DownloadID: downloadID})
	return n > 0, err
}
