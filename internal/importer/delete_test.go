package importer

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sudokvn/garner/internal/api"
	"github.com/sudokvn/garner/internal/importer/guard"
	"github.com/sudokvn/garner/internal/store"
)

// An automatic download for one episode can hold another that its name
// did not mention. It must not undo Delete and ignore.
func TestIgnoreUnadvertisedEpisode(t *testing.T) {
	ctx := t.Context()
	e, _ := setup(t, german)
	old := filepath.Join(e.share, "library", "tv", "S01E02.mkv")
	if err := os.WriteFile(old, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.st.SetEpisodeFile(ctx, store.EpisodeFile{EpisodeID: 102, Path: old, Size: 3}, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	f, _, err := e.st.EpisodeFile(ctx, 102)
	if err != nil {
		t.Fatal(err)
	}
	if _, result, err := e.svc.DeleteEpisodeFile(ctx, 102, api.DeleteEpisodeFile{Revision: f.Revision, Identity: guard.Identity(old), Ignore: true}); err != nil || result.Files != 1 {
		t.Fatalf("delete: %+v, %v", result, err)
	}
	job := filepath.Join(e.share, jobDir)
	if err := os.Rename(filepath.Join(job, "x7f3a.mkv"), filepath.Join(job, "Harbor.Precinct.Night.Shift.S01E01.mkv")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(job, "Harbor.Precinct.Night.Shift.S01E02.mkv"), make([]byte, 1000), 0o600); err != nil {
		t.Fatal(err)
	}
	e.svc.Work(ctx)
	if _, found, err := e.st.EpisodeFile(ctx, 101); err != nil || !found {
		t.Errorf("wanted episode not imported: %v", err)
	}
	if ignored, err := e.st.EpisodeIgnored(ctx, 102); err != nil || !ignored {
		t.Errorf("automatic import brought the ignored episode back: %v", err)
	}
}

// After a crash the removal plan must not delete an equally large file
// someone put at the same path, or that file's subtitles.
func TestDeleteLeavesReplacement(t *testing.T) {
	ctx := t.Context()
	e, _ := setup(t, german)
	dir := filepath.Join(e.share, "library", "tv")
	write := func(name string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("new"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	path := write("S01E02.mkv")
	if err := e.st.SetEpisodeFile(ctx, store.EpisodeFile{EpisodeID: 102, Path: path, Size: 3}, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	f, _, err := e.st.EpisodeFile(ctx, 102)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.st.RemoveEpisodeFile(ctx, 102, api.DeleteEpisodeFile{Revision: f.Revision, Identity: guard.Identity(path)}); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(write("replacement.mkv"), path); err != nil {
		t.Fatal(err)
	}
	sub := write("S01E02.de.srt")
	e.svc.finishChanges(ctx)
	for _, p := range []string{path, sub} {
		if _, err := os.Stat(p); err != nil {
			t.Error(err)
		}
	}
	if changes, err := e.st.FileChanges(ctx); err != nil || len(changes) != 0 {
		t.Fatalf("stale removal: %v, %v", changes, err)
	}
}

// TestDeleteFiles checks that deleting a show removes its videos, their
// subtitles and the folders left empty, but nothing garner did not put
// there and never the library root.
func TestDeleteFiles(t *testing.T) {
	ctx := context.Background()
	e, _ := setup(t, german)
	root := filepath.Join(e.share, "library", "tv")
	show := filepath.Join(root, "Harbor.Precinct.2013.[tvdbid-42]")
	write := func(rel string) string {
		t.Helper()
		p := filepath.Join(show, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	a := write("Season.01/Harbor.Precinct.2013.S01E01.Pilot.WEBDL-1080p.DE-EXAMPLE.mkv")
	write("Season.01/Harbor.Precinct.2013.S01E01.Pilot.WEBDL-1080p.DE-EXAMPLE.de.srt")
	b := write("Season.02/Harbor.Precinct.2013.S02E01.Return.WEBDL-1080p.DE-EXAMPLE.mkv")
	notes := write("Season.02/notes.txt") // someone else's file
	outside := filepath.Join(root, "Other.Show.mkv")
	if err := os.WriteFile(outside, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for episode, path := range map[int64]string{101: a, 102: b} {
		if err := e.st.SetEpisodeFile(ctx, store.EpisodeFile{EpisodeID: episode, Path: path, Size: 1}, 0, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.svc.claimFiles(ctx, []string{a, outside}); err == nil {
		t.Fatal("claimed a file the database does not record")
	}
	claimed, err := e.svc.claimFiles(ctx, []string{a, b})
	if err != nil {
		t.Fatal(err)
	}

	removed, problems := e.svc.deleteFiles(ctx, 42, claimed)
	if len(removed) != 2 || len(problems) != 0 {
		t.Fatalf("removed %v, problems %v; want 2 files and none", removed, problems)
	}
	for _, gone := range []string{filepath.Join(show, "Season.01"), b} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("%s still exists", gone)
		}
	}
	for _, kept := range []string{notes, show, outside, root} {
		if _, err := os.Stat(kept); err != nil {
			t.Errorf("%s was removed: %v", kept, err)
		}
	}

	// Once the other file is gone too, the empty folders go, the root stays.
	// A file that is gone already is no problem.
	os.Remove(notes)
	if removed, problems := e.svc.deleteFiles(ctx, 42, claimed[1:]); len(removed) != 0 || len(problems) != 0 {
		t.Errorf("deleting a file that is gone: removed %v, problems %v", removed, problems)
	}
	if _, err := os.Stat(show); !os.IsNotExist(err) {
		t.Error("the empty show folder stayed")
	}
	if _, err := os.Stat(root); err != nil {
		t.Errorf("the library root was removed: %v", err)
	}
}
