package store

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sudokvn/garner/internal/api"
)

// TestRemoveEpisodeFile deletes only the file the user saw, never one a
// running download or import still holds or that holds other episodes,
// and keeps an ignored episode out of the monitor, searches of missing
// episodes, the counts and the upcoming list, across restarts and
// catalogue refreshes, until a file is recorded for it again.
func TestRemoveEpisodeFile(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	log := slog.New(slog.DiscardHandler)
	st, err := Open(ctx, dir, log)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { st.Close() }()
	now := time.Date(2026, 10, 14, 12, 0, 0, 0, time.Local)
	ep := func(id int64, aired string, n int) Episode {
		return Episode{ID: id, Aired: aired, Numbers: map[string]Position{"official": {Season: 1, Number: n}}}
	}
	show := SeriesData{
		Series: Series{ID: 42, Slug: "harbor-precinct", Name: "Harbor Precinct", OriginalLanguage: "deu", OriginalCountry: "deu",
			Status: "Continuing", DefaultOrder: "official", TVDBUpdated: "x", Type: "tv", Monitor: MonitorAll},
		Episodes: []Episode{ep(101, "2026-10-01", 1), ep(102, "2026-10-12", 2), ep(103, "2026-10-12", 3), ep(104, "2026-10-12", 4),
			ep(105, "2026-10-12", 5), ep(106, "2026-10-12", 6)},
	}
	if err := st.SaveSeries(ctx, show, false, now); err != nil {
		t.Fatal(err)
	}
	record := func(episode int64, path string, downloadID int64) {
		t.Helper()
		if _, err := st.RecordFiles(ctx, []EpisodeFile{{EpisodeID: episode, Path: path, Size: 10, Tier: "German 720p"}}, downloadID, now, nil); err != nil {
			t.Fatal(err)
		}
	}
	revision := func(episode int64) string {
		t.Helper()
		f, found, err := st.EpisodeFile(ctx, episode)
		if err != nil || !found {
			t.Fatalf("file of episode %d: found %v, %v", episode, found, err)
		}
		if f.SeriesID != 42 || f.Revision == "" {
			t.Fatalf("file of episode %d: %+v, want show 42 and a revision", episode, f)
		}
		return f.Revision
	}
	start := func(episode int64, episodes ...int64) Download {
		t.Helper()
		d, err := st.StartDownload(ctx, Download{EpisodeID: episode, Title: "Harbor.Precinct.S01.German.1080p.WEB-GRP", Link: "x",
			Tier: "German 1080p", Episodes: episodes}, now)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	// imported gives a download imported files, in an import state.
	imported := func(d Download, state api.ImportState, files ...ImportFile) {
		t.Helper()
		d.State = Completed
		if err := st.UpdateDownload(ctx, d, now); err != nil {
			t.Fatal(err)
		}
		if err := st.UpdateImport(ctx, d.ID, Import{State: state, Files: files}, now); err != nil {
			t.Fatal(err)
		}
	}

	// Episode 101's file is replaced at the same path: the revision the
	// user saw no longer deletes it.
	record(101, "/lib/S01E01.mkv", 0)
	seen := revision(101)
	record(101, "/lib/S01E01.mkv", 0)
	if err := st.RemoveEpisodeFile(ctx, 101, api.DeleteEpisodeFile{Revision: seen, Ignore: true}); !errors.Is(err, ErrFileChanged) {
		t.Fatalf("stale revision: %v, want ErrFileChanged", err)
	}
	if err := st.RemoveEpisodeFile(ctx, 103, api.DeleteEpisodeFile{Revision: "x", Ignore: true}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no file: %v, want ErrNotFound", err)
	}
	// A double episode's file holds 104 too.
	record(103, "/lib/S01E03-E04.mkv", 0)
	record(104, "/lib/S01E03-E04.mkv", 0)
	if err := st.RemoveEpisodeFile(ctx, 103, api.DeleteEpisodeFile{Revision: revision(103), Ignore: true}); !errors.Is(err, ErrSharedFile) {
		t.Fatalf("shared file: %v, want ErrSharedFile", err)
	}
	// A running pack for another episode holds 101.
	pack := start(105, 101, 105)
	if err := st.RemoveEpisodeFile(ctx, 101, api.DeleteEpisodeFile{Revision: revision(101), Ignore: true}); !errors.Is(err, ErrBusy) {
		t.Fatalf("pack running: %v, want ErrBusy", err)
	}
	pack.State = Failed
	if err := st.UpdateDownload(ctx, pack, now); err != nil {
		t.Fatal(err)
	}
	// garner is moving the file.
	if err := st.PlanMove(ctx, "/lib/S01E01.mkv", "/lib/Harbor/S01E01.mkv"); err != nil {
		t.Fatal(err)
	}
	if err := st.RemoveEpisodeFile(ctx, 101, api.DeleteEpisodeFile{Revision: revision(101), Ignore: true}); !errors.Is(err, ErrBusy) {
		t.Fatalf("move planned: %v, want ErrBusy", err)
	}
	if err := st.DropFileChange(ctx, "/lib/S01E01.mkv"); err != nil {
		t.Fatal(err)
	}
	// An import waits for Jellyfin to confirm the file.
	scanning := start(101)
	imported(scanning, ImportScanning, ImportFile{Source: "/dl/s.mkv", Target: "/lib/S01E01.mkv", Episodes: []int64{101}})
	if err := st.RemoveEpisodeFile(ctx, 101, api.DeleteEpisodeFile{Revision: revision(101), Ignore: true}); !errors.Is(err, ErrBusy) {
		t.Fatalf("import waiting for Jellyfin: %v, want ErrBusy", err)
	}
	imported(scanning, ImportDone)

	// An upgrade of 101 failed; its import of an earlier release waits for
	// Jellyfin. Deleting the file ends that wait and the failure's warning.
	unverified := start(101)
	imported(unverified, ImportUnverified, ImportFile{Source: "/dl/a.mkv", Target: "/lib/S01E01.mkv", Episodes: []int64{101}})
	record(101, "/lib/S01E01.mkv", unverified.ID)
	upgrade := start(101)
	upgrade.State, upgrade.Retryable = Failed, true
	if err := st.UpdateDownload(ctx, upgrade, now); err != nil {
		t.Fatal(err)
	}
	if err := st.RemoveEpisodeFile(ctx, 101, api.DeleteEpisodeFile{Revision: revision(101), Ignore: true}); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := st.EpisodeFile(ctx, 101); found {
		t.Fatal("the file's record stayed")
	}
	if planned, err := st.PlannedRemoval(ctx, "/lib/S01E01.mkv"); err != nil || !planned {
		t.Fatalf("removal planned: %v, %v; want planned", planned, err)
	}
	if d, _ := st.GetDownload(ctx, unverified.ID); d.Import.State != ImportDone {
		t.Errorf("unconfirmed import after the deletion: %q, want it ended so a retry cannot claim the file back", d.Import.State)
	}
	if d, _ := st.GetDownload(ctx, upgrade.ID); d.State != Failed || d.Acknowledged.IsZero() {
		t.Errorf("failed upgrade: %+v, want kept as failed with its warning cleared", d)
	}
	// A takeover that found the file before it went does not bring it back.
	if took, err := st.TakeOverFile(ctx, EpisodeFile{EpisodeID: 101, Path: "/lib/S01E01.mkv", Size: 10}, now); err != nil || took {
		t.Fatalf("takeover of a file planned for removal: %v, %v", took, err)
	}

	// Plain delete: 102 is missing like any other episode. The pack it
	// came from waits for Jellyfin to confirm 106's file alone.
	pack = start(106, 102, 106)
	imported(pack, ImportUnverified, ImportFile{Source: "/dl/2.mkv", Target: "/lib/S01E02.mkv", Episodes: []int64{102}},
		ImportFile{Source: "/dl/6.mkv", Target: "/lib/S01E06.mkv", Episodes: []int64{106}})
	record(102, "/lib/S01E02.mkv", pack.ID)
	record(106, "/lib/S01E06.mkv", pack.ID)
	if err := st.RemoveEpisodeFile(ctx, 102, api.DeleteEpisodeFile{Revision: revision(102), Ignore: false}); err != nil {
		t.Fatal(err)
	}
	if d, _ := st.GetDownload(ctx, pack.ID); d.Import.State != ImportUnverified || len(d.Import.Files) != 1 || d.Import.Files[0].Target != "/lib/S01E06.mkv" {
		t.Errorf("pack import after deleting one of its files: %q with %+v; want unconfirmed with 106's file alone", d.Import.State, d.Import.Files)
	}

	// The ignore holds across a restart and a catalogue refresh.
	st.Close()
	if st, err = Open(ctx, dir, log); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateSeries(ctx, show, false, now); err != nil {
		t.Fatal(err)
	}
	ignored, err := st.IgnoredEpisodes(ctx, 42)
	if err != nil || !ignored[101] || len(ignored) != 1 {
		t.Fatalf("ignored: %v, %v; want only 101", ignored, err)
	}
	if ok, err := st.EpisodeIgnored(ctx, 101); err != nil || !ok {
		t.Fatalf("episode 101 ignored: %v, %v", ok, err)
	}

	ids := func(ws []Wanted) []int64 {
		var out []int64
		for _, w := range ws {
			out = append(out, w.EpisodeID)
		}
		slices.Sort(out)
		return out
	}
	sched := Schedule{Recent: 14 * 24 * time.Hour, MissingRecent: time.Hour, MissingOlder: time.Hour}
	wanted, err := st.Wanted(ctx, now, sched)
	if err != nil {
		t.Fatal(err)
	}
	missing, err := st.Missing(ctx, now, 42)
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(wanted); !slices.Equal(got, []int64{102, 105}) {
		t.Errorf("monitor gets %v, want 102 and 105", got)
	}
	if got := ids(missing); !slices.Equal(got, []int64{102, 105}) {
		t.Errorf("search of missing episodes gets %v, want 102 and 105", got)
	}
	summary, states, err := st.ShowStatus(ctx, 42, now, &sched)
	if err != nil {
		t.Fatal(err)
	}
	if summary.Aired != 5 || summary.Imported != 3 || summary.Counts[EpisodeFailed]+summary.Counts[EpisodeNotSearched] != 2 {
		t.Errorf("summary: aired %d, imported %d, counts %v; want 5 aired, 3 imported, 2 missing", summary.Aired, summary.Imported, summary.Counts)
	}
	for _, s := range states {
		switch s.EpisodeID {
		case 101:
			if !s.Ignored || s.State != "" || s.NextRetry != nil || s.FileRevision != "" {
				t.Errorf("ignored episode: %+v, want ignored, no state, no search", s)
			}
		case 102:
			if s.Ignored || s.State != EpisodeNotSearched || s.NextRetry == nil {
				t.Errorf("deleted episode: %+v, want missing and searched by the monitor", s)
			}
		case 103:
			if s.FileRevision != revision(103) {
				t.Errorf("episode 103's file revision %q, want the store's", s.FileRevision)
			}
		}
	}
	upcoming, err := st.Upcoming(ctx, time.Date(2026, 10, 2, 12, 0, 0, 0, time.Local), &sched)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(upcoming, func(u api.UpcomingEpisode) bool { return u.EpisodeID == 101 }) {
		t.Errorf("upcoming lists the ignored episode: %+v", upcoming)
	}

	// garner starts no release of its own choice that holds it; the user
	// may choose one.
	if _, err := st.StartDownload(ctx, Download{EpisodeID: 101, Title: "x", Link: "x"}, now); !errors.Is(err, ErrIgnored) {
		t.Errorf("garner's own download of the ignored episode: %v, want ErrIgnored", err)
	}
	if _, err := st.StartDownload(ctx, Download{EpisodeID: 102, Title: "x", Link: "x", Episodes: []int64{101, 102}}, now); !errors.Is(err, ErrIgnored) {
		t.Errorf("garner's own pack holding the ignored episode: %v, want ErrIgnored", err)
	}
	if _, err := st.StartDownload(ctx, Download{EpisodeID: 102, Title: "x", Link: "x", Episodes: []int64{101, 102}, Manual: true}, now); err != nil {
		t.Errorf("the user's pack holding the ignored episode: %v", err)
	}

	// Importing a file again by hand restores it.
	record(101, "/lib/S01E01.mkv", 0)
	if ok, _ := st.EpisodeIgnored(ctx, 101); ok {
		t.Error("episode 101 is still ignored after a file was recorded for it")
	}
}
