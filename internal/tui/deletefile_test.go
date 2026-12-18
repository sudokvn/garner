package tui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/sudokvn/garner/internal/api"
	"github.com/sudokvn/garner/internal/client"
	"github.com/sudokvn/garner/internal/connect"
)

// harborDetail is Harbor Precinct as the server reports it: S01E01 and
// S01E04 in the library, S01E02 missing, and S01E03 in the library while
// its upgrade downloads.
func harborDetail() api.SeriesDetail {
	var episodes []api.Episode
	for n := 1; n <= 4; n++ {
		episodes = append(episodes, api.Episode{ID: int64(100 + n), Aired: "2026-01-01", Name: fmt.Sprintf("Tide %d", n),
			Numbers: map[string]api.Position{"official": {Season: 1, Number: n}}})
	}
	upgrade := api.Download{ID: 9, EpisodeID: 103, Title: "Harbor.Precinct.S01E03.German.DL.1080p.WEB-GRP", State: api.Downloading,
		JobID: "job-9", Replaces: "German 720p"}
	return api.SeriesDetail{
		SeriesData: api.SeriesData{Series: api.Series{ID: 42, Name: "Harbor Precinct", DefaultOrder: "official", Type: api.TypeTV}, Episodes: episodes},
		States: []api.EpisodeStatus{
			{EpisodeID: 101, State: api.EpisodeImported, Size: 1400e6, Tier: "German 1080p", FileRevision: "rev-1"},
			{EpisodeID: 102, State: api.EpisodeNotSearched},
			{EpisodeID: 103, State: api.EpisodeDownloading, Size: 700e6, Tier: "German 720p", FileRevision: "rev-3", Download: &upgrade},
			{EpisodeID: 104, State: api.EpisodeImported, Size: 1500e6, Tier: "German 1080p", FileRevision: "rev-4"},
		},
	}
}

// harborFile is the file of one of its episodes as the Episode screen
// loads it.
func harborFile(revision string) *api.EpisodeFile {
	return &api.EpisodeFile{Path: "/library/Harbor Precinct/Season 01/Harbor Precinct - S01E01.mkv", Size: 1400e6, Revision: revision, Identity: "disk"}
}

// fileApp is an app on Harbor Precinct's Show screen, the cursor on
// S01E01, or on that episode's screen.
func fileApp(cl *client.Client, onEpisode bool) (*app, *showScreen, *episodeScreen) {
	sess := &session{client: cl}
	a := &app{sess: sess, library: newLibrary(sess), width: 120, height: 36}
	show := newShow(sess, a.library, 42, "Harbor Precinct", "")
	show.setDetail(harborDetail())
	show.cursor = rowKey{season: 1, episode: 101}
	a.screen = show
	if !onEpisode {
		return a, show, nil
	}
	episode := newEpisode(sess, show, 101)
	episode.detail = &api.EpisodeDetail{File: harborFile("rev-1")}
	a.screen = episode
	return a, show, episode
}

// offersDelete reports whether the screen's key bar shows d as a key that
// runs, and fails when the palette says otherwise.
func offersDelete(t *testing.T, name string, s screen, bar string) bool {
	t.Helper()
	on := false
	for _, part := range strings.Split(bar, keyGap) {
		if strings.HasPrefix(ansi.Strip(part), "d delete file") {
			on = strings.Contains(part, sKey.Render("d"))
		}
	}
	if offered := slices.ContainsFunc(screenActions(s), func(e paletteEntry) bool { return e.key == "d" }); offered != on {
		t.Errorf("%s: the key bar offers d: %v, the palette: %v", name, on, offered)
	}
	return on
}

// settle runs a command and feeds what it brings to the app, and likewise
// the commands that follow, as the program would.
func settle(a *app, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	switch msg := cmd().(type) {
	case nil:
	case tea.BatchMsg:
		for _, c := range msg {
			settle(a, c)
		}
	default:
		_, next := a.update(msg)
		settle(a, next)
	}
}

func fileRecorder(t *testing.T) (*recorder, *client.Client) {
	t.Helper()
	b, _ := json.Marshal(api.EpisodeDetail{File: harborFile("rev-1")})
	return recorderWithEpisode(t, string(b))
}

// The Show screen loads the file before asking; Episode already has it.
func askFile(a *app) { settle(a, sendKeys(a, "d")) }

// TestDeleteFileAsksFirst checks what d deletes on the Show screen and the
// Episode screen: one episode's file, never a season, a missing episode or
// one whose download runs. The question opens on Cancel, Cancel and Escape
// send no deletion, and Delete and Delete and ignore send the
// episode and the revision of the file the question named.
func TestDeleteFileAsksFirst(t *testing.T) {
	const request = "DELETE /api/v1/episodes/101/file"
	for _, onEpisode := range []bool{false, true} {
		name := map[bool]string{false: "Show", true: "Episode"}[onEpisode]
		rec, cl := fileRecorder(t)
		a, show, episode := fileApp(cl, onEpisode)
		bar := func() string {
			if onEpisode {
				return episode.bottom()
			}
			return show.bottom()
		}
		asking := func() bool {
			if onEpisode {
				return episode.deleting.open
			}
			return show.deleting.open
		}

		// Rows d must leave alone: nothing opens and nothing is sent.
		refused := map[string]func(){
			"a season":                 func() { show.cursor = rowKey{season: 1} },
			"a missing episode":        func() { show.cursor = rowKey{season: 1, episode: 102} },
			"an episode that upgrades": func() { show.cursor = rowKey{season: 1, episode: 103} },
		}
		if onEpisode {
			refused = map[string]func(){
				"a missing episode": func() { episode.id, episode.detail = 102, &api.EpisodeDetail{} },
				"an episode that upgrades": func() {
					episode.id, episode.detail = 103, &api.EpisodeDetail{File: harborFile("rev-3"), Downloads: []api.Download{*show.detail.States[2].Download}}
				},
				"a download that started here first": func() {
					episode.detail = &api.EpisodeDetail{File: harborFile("rev-1"), Downloads: []api.Download{{ID: 8, EpisodeID: 101, State: api.Queued}}}
				},
				"a submission without a job ID": func() {
					episode.detail = &api.EpisodeDetail{File: harborFile("rev-1"), Downloads: []api.Download{{EpisodeID: 101, State: api.Submitting}}}
				},
				"a file the show names otherwise": func() { episode.detail = &api.EpisodeDetail{File: harborFile("rev-0")} },
			}
		}
		for row, place := range refused {
			place()
			if offersDelete(t, name+", "+row, a.screen, bar()) {
				t.Errorf("%s: d is offered on %s", name, row)
			}
			if cmd := sendKeys(a, "d"); cmd != nil || asking() || a.screen.(capturer).captures() {
				t.Fatalf("%s: d acted on %s: asking %v", name, row, asking())
			}
			a, show, episode = fileApp(cl, onEpisode)
		}

		if !offersDelete(t, name, a.screen, bar()) {
			t.Fatalf("%s: d is not offered on an episode in the library\n%s", name, ansi.Strip(bar()))
		}
		askFile(a)
		view := ansi.Strip(a.screen.view(120, 36))
		for _, want := range []string{"Delete the file of S01E01?", "Harbor Precinct · S01E01 Tide 1 · 1.4 GB", "> Cancel", "Delete and ignore",
			"removes the file and its subtitles", "garner may download the episode again", "until you download a release by hand", "esc cancel"} {
			if !strings.Contains(view, want) {
				t.Fatalf("%s: the question lacks %q:\n%s", name, want, view)
			}
		}
		if !a.screen.(capturer).captures() {
			t.Errorf("%s: the question does not take every key", name)
		}
		// Narrow: every answer still shows in full, one under the other.
		narrow := ansi.Strip(a.screen.view(40, 36))
		for _, want := range []string{"│  > Cancel", "│    Delete ", "│    Delete and ignore ", "by hand"} {
			if !strings.Contains(narrow, want) {
				t.Errorf("%s at 40 columns: the question lacks %q:\n%s", name, want, narrow)
			}
		}
		// Cancel is preselected; Escape cancels from any answer.
		if cmd := sendKeys(a, "enter"); cmd != nil || asking() {
			t.Errorf("%s: enter on Cancel: command %v, still asking %v", name, cmd != nil, asking())
		}
		askFile(a)
		if cmd := sendKeys(a, "right", "right", "esc"); cmd != nil || asking() {
			t.Errorf("%s: esc: command %v, still asking %v", name, cmd != nil, asking())
		}
		if made := rec.made("DELETE"); len(made) != 0 {
			t.Fatalf("%s: cancelling asked the server: %v", name, made)
		}

		for i, tc := range []struct {
			keys []string
			body string
		}{
			{[]string{"right", "enter"}, `{"revision":"rev-1","identity":"disk","ignore":false}`},
			{[]string{"right", "right", "enter"}, `{"revision":"rev-1","identity":"disk","ignore":true}`},
		} {
			askFile(a)
			cmd := sendKeys(a, tc.keys...)
			if cmd == nil {
				t.Fatalf("%s: %v sent nothing", name, tc.keys)
			}
			// Keys pressed while the answer is on its way do nothing.
			if again := sendKeys(a, "d", "right", "enter"); again != nil || asking() {
				t.Errorf("%s: a second delete started while the first runs", name)
			}
			a.update(cmd())
			if made := rec.made("DELETE"); len(made) != i+1 || made[i] != request || rec.body(request) != tc.body {
				t.Fatalf("%s: %v asked %v with %s, want %s", name, tc.keys, made, rec.body(request), tc.body)
			}
			if a.screen.(capturer).captures() {
				t.Fatalf("%s: the screen still takes every key after the answer", name)
			}
		}
	}
}

// TestDeleteFileKeepsItsTarget checks the question while the screen
// behind it changes: its answer deletes the file it named, not the row the
// cursor is on by then, and a file that was replaced or that a download
// started for closes the question with nothing deleted.
func TestDeleteFileKeepsItsTarget(t *testing.T) {
	rec, cl := fileRecorder(t)
	a, show, _ := fileApp(cl, false)

	// The cursor ends up on S01E04 while the question about S01E01 is open.
	askFile(a)
	a.update(seriesMsg{from: show, detail: harborDetail()})
	show.cursor = rowKey{season: 1, episode: 104}
	cmd := sendKeys(a, "right", "enter")
	if cmd == nil {
		t.Fatal("Delete sent nothing after a refresh that changed nothing")
	}
	a.update(cmd())
	const first = "DELETE /api/v1/episodes/101/file"
	if made := rec.made("DELETE"); len(made) != 1 || made[0] != first || rec.body(first) != `{"revision":"rev-1","identity":"disk","ignore":false}` {
		t.Fatalf("Delete asked %v with %s, want S01E01's file as the question named it", made, rec.body(first))
	}

	changes := map[string]func(*api.SeriesDetail){
		"an upgrade replaced the file": func(d *api.SeriesDetail) { d.States[0].FileRevision = "rev-2" },
		"the file is gone":             func(d *api.SeriesDetail) { d.States[0] = api.EpisodeStatus{EpisodeID: 101, State: api.EpisodeWaiting} },
		"an upgrade started": func(d *api.SeriesDetail) {
			d.States[0].State, d.States[0].Download = api.EpisodeDownloading, &api.Download{ID: 8, EpisodeID: 101, State: api.Queued}
		},
	}
	for name, change := range changes {
		for _, onEpisode := range []bool{false, true} {
			rec, cl := fileRecorder(t)
			a, show, _ := fileApp(cl, onEpisode)
			askFile(a)
			sendKeys(a, "right")
			d := harborDetail()
			change(&d)
			a.update(seriesMsg{from: show, detail: d})
			view := ansi.Strip(a.screen.view(120, 36))
			if a.screen.(capturer).captures() || strings.Contains(view, "Delete the file of") || !strings.Contains(view, "The file of S01E01 changed, so nothing was deleted.") {
				t.Errorf("%s, on the episode %v: the question stayed open or closed without saying why:\n%s", name, onEpisode, view)
			}
			sendKeys(a, "enter")
			if made := rec.made("DELETE"); len(made) != 0 {
				t.Errorf("%s, on the episode %v: deleted all the same: %v", name, onEpisode, made)
			}
		}
	}

	// The Episode screen's own file changed: its page loaded again.
	rec, cl = newRecorder(t)
	a, _, episode := fileApp(cl, true)
	sendKeys(a, "d", "right")
	a.update(episodeMsg{from: episode, detail: api.EpisodeDetail{File: harborFile("rev-2")}})
	if cmd := sendKeys(a, "enter"); cmd != nil || episode.deleting.open || len(rec.made("DELETE")) != 0 {
		t.Errorf("the Episode screen deleted a file that was replaced: %v", rec.made("DELETE"))
	}
}

// TestDeleteFileAnswer checks what follows the server's answer on both
// screens: a refusal shows the server's sentence and leaves the screen
// usable, a file the server could not remove yet is never reported as
// deleted, nor one that was already gone, success says what was deleted,
// and all of them load the show, the episode and the library again, for
// their states and counts.
func TestDeleteFileAnswer(t *testing.T) {
	for _, onEpisode := range []bool{false, true} {
		var mu sync.Mutex
		var gets []string
		var answer any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			switch {
			case r.Method == http.MethodDelete:
				if _, refused := answer.(api.ErrorBody); refused {
					w.WriteHeader(http.StatusConflict)
				}
				json.NewEncoder(w).Encode(answer)
			case r.URL.Path == "/api/v1/series/42":
				gets = append(gets, r.URL.Path)
				json.NewEncoder(w).Encode(harborDetail())
			case r.URL.Path == "/api/v1/episodes/101":
				gets = append(gets, r.URL.Path)
				json.NewEncoder(w).Encode(api.EpisodeDetail{File: harborFile("rev-1")})
			case r.URL.Path == "/api/v1/series":
				gets = append(gets, r.URL.Path)
				json.NewEncoder(w).Encode([]api.Show{})
			default:
				json.NewEncoder(w).Encode(struct{}{})
			}
		}))
		defer srv.Close()
		cl, err := client.New(connect.Code{URL: srv.URL, Token: "test"})
		if err != nil {
			t.Fatal(err)
		}
		a, _, _ := fileApp(cl, onEpisode)
		want := []string{"/api/v1/series", "/api/v1/series/42"}
		if onEpisode {
			want = []string{"/api/v1/episodes/101", "/api/v1/series", "/api/v1/series/42"}
		}
		remove, ignore := []string{"right", "enter"}, []string{"right", "right", "enter"}
		for _, tc := range []struct {
			answer any
			keys   []string
			says   string
		}{
			{api.ErrorBody{Error: "the file changed since garner listed it"}, remove,
				"✗ Could not delete the file of S01E01: the file changed since garner listed it"},
			{api.Deleted{Problems: []string{"garner will retry removing the file: permission denied"}}, ignore,
				"✗ garner will retry removing the file: permission denied"},
			{api.Deleted{Problems: []string{}}, remove, "✓ The file of S01E01 was already gone"},
			{api.Deleted{Files: 2, Bytes: 1400e6, Problems: []string{}}, ignore,
				"✓ Deleted 2 files of S01E01, 1.4 GB · garner ignores the episode now"},
		} {
			askFile(a)
			mu.Lock()
			answer, gets = tc.answer, nil
			mu.Unlock()
			cmd := sendKeys(a, tc.keys...)
			if cmd == nil {
				t.Fatalf("on the episode %v: %v sent nothing", onEpisode, tc.keys)
			}
			_, next := a.update(cmd())
			view := ansi.Strip(a.screen.view(120, 36))
			if !strings.Contains(view, tc.says) || a.screen.(capturer).captures() {
				t.Errorf("on the episode %v: want %q on a screen that takes keys again:\n%s", onEpisode, tc.says, view)
			}
			if deleted := strings.Contains(view, "Deleted"); deleted != strings.Contains(tc.says, "Deleted") {
				t.Errorf("on the episode %v: reports a deletion that did not happen:\n%s", onEpisode, view)
			}
			settle(a, next)
			mu.Lock()
			slices.Sort(gets)
			if !slices.Equal(gets, want) {
				t.Errorf("on the episode %v, after %q: loaded %v again, want %v", onEpisode, tc.says, gets, want)
			}
			mu.Unlock()
		}
	}
}

// TestIgnoredEpisode shows on both screens that the monitor ignores an
// episode, and keeps the search for a release to download by hand.
func TestIgnoredEpisode(t *testing.T) {
	_, cl := newRecorder(t)
	a, show, episode := fileApp(cl, true)
	d := harborDetail()
	d.States[1].Ignored = true
	show.setDetail(d)
	show.cursor = rowKey{season: 1, episode: 102}
	if view := ansi.Strip(show.view(120, 36)); !strings.Contains(view, "ignored · missing") {
		t.Errorf("the Show screen does not say S01E02 is ignored:\n%s", view)
	}
	if label, ok := show.action("s", ""); !ok || label != "new search" || show.enterLabel() != "search" {
		t.Errorf("the ignored episode cannot be searched from the Show screen: s %q %v, enter %q", label, ok, show.enterLabel())
	}
	episode.id, episode.detail = 102, &api.EpisodeDetail{Ignored: true}
	view := ansi.Strip(a.screen.view(120, 36))
	if !strings.Contains(view, "Ignored  garner leaves this episode alone until you download a release by hand; s searches") || !can(episode, "s") {
		t.Errorf("the Episode screen does not say the episode is ignored, or does not search:\n%s", view)
	}
}
