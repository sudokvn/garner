package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sudokvn/garner/internal/api"
	"github.com/sudokvn/garner/internal/config"
	"github.com/sudokvn/garner/internal/importer"
	"github.com/sudokvn/garner/internal/jellyfin"
	"github.com/sudokvn/garner/internal/store"
)

// A confirmation authorises one particular episode file, not a path and
// not the next version the importer puts there while the question is open.
func TestDeleteEpisodeFile(t *testing.T) {
	ctx := t.Context()
	s, st, call := profileServer(t)
	data, err := st.LoadSeries(ctx, 42)
	if err != nil {
		t.Fatal(err)
	}
	data.Episodes = []store.Episode{
		{ID: 101, Aired: "2026-01-01", Numbers: map[string]store.Position{"official": {Season: 1, Number: 1}}},
		{ID: 102, Aired: "2026-01-08", Numbers: map[string]store.Position{"official": {Season: 1, Number: 2}}},
	}
	if err := st.UpdateSeries(ctx, data, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	write := func(name string) string {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.WriteFile(path, []byte("video"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	first, second := write("Pilot.mkv"), write("Pilot.Part.2.mkv")
	sub, other := write("Pilot.de.srt"), write("Pilot.Part.2.de.srt")
	set := func(id int64, path string) {
		t.Helper()
		if err := st.SetEpisodeFile(ctx, store.EpisodeFile{EpisodeID: id, Path: path, Size: 5}, 0, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	set(101, first)
	set(102, first)
	deleted := make(chan string, 2)
	jf := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Updates []struct{ Path, UpdateType string }
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Updates) != 1 || body.Updates[0].UpdateType != "Deleted" {
			t.Error("expected one Jellyfin deletion")
			return
		}
		deleted <- body.Updates[0].Path
		w.WriteHeader(http.StatusNoContent)
	}))
	defer jf.Close()
	s.imports = importer.New(st, nil, jellyfin.New(jf.URL, "key", jf.Client()), importer.Options{
		Library: config.Library{TV: root}, JellyfinPaths: config.PathMap{"/tv": root},
	}, s.log)
	const episode = "/api/v1/episodes/101"
	get := func() api.EpisodeDetail {
		t.Helper()
		code, body := call(http.MethodGet, episode, "")
		var detail api.EpisodeDetail
		if code != http.StatusOK || json.Unmarshal([]byte(body), &detail) != nil {
			t.Fatalf("episode: %d %s", code, body)
		}
		return detail
	}
	remove := func(file *api.EpisodeFile, want int) {
		t.Helper()
		req, _ := json.Marshal(api.DeleteEpisodeFile{Revision: file.Revision, Identity: file.Identity, Ignore: true})
		code, body := call(http.MethodDelete, episode+"/file", string(req))
		if code != want {
			t.Fatalf("delete: %d %s, want %d", code, body, want)
		}
	}
	remove(&api.EpisodeFile{}, http.StatusBadRequest)
	seen := get().File
	remove(seen, http.StatusConflict) // shared file
	set(102, second)
	set(101, first) // a new file under the old name
	remove(seen, http.StatusConflict)
	if _, err := os.Stat(first); err != nil || len(deleted) != 0 {
		t.Fatal("a refused request removed the file or notified Jellyfin")
	}
	seen = get().File
	// A file replaced outside garner has no new database revision. An
	// equal-sized replacement must still survive the old confirmation.
	if err := os.Rename(write("replacement.mkv"), first); err != nil {
		t.Fatal(err)
	}
	remove(seen, http.StatusConflict)
	remove(get().File, http.StatusOK)
	if got := get(); got.File != nil || !got.Ignored {
		t.Fatalf("episode after deletion: %+v", got)
	}
	if len(deleted) != 1 || <-deleted != "/tv/Pilot.mkv" {
		t.Error("Jellyfin was not told about the deleted episode")
	}
	for _, path := range []string{first, sub} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("file not deleted: %s", path)
		}
	}
	for _, path := range []string{second, other} {
		if _, err := os.Stat(path); err != nil {
			t.Error(err)
		}
	}
	if sh, _, err := st.ShowStatus(ctx, 42, time.Now(), nil); err != nil || sh.Imported != 1 || sh.Bytes != 5 {
		t.Errorf("remaining library: %+v, %v", sh, err)
	}
}
