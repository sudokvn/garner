package tui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/sudokvn/garner/internal/api"
	"github.com/sudokvn/garner/internal/client"
	"github.com/sudokvn/garner/internal/connect"
)

// A folded season is one rule, not a series of requests for its current
// episodes. Both episode screens change only the selected episode.
func TestMonitorKeys(t *testing.T) {
	requests := make(chan api.MonitorChoice, 3)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var choice api.MonitorChoice
		if r.Method != http.MethodPut || r.URL.Path != "/api/v1/series/42/monitor" || json.NewDecoder(r.Body).Decode(&choice) != nil {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		requests <- choice
		d := harborDetail()
		d.Series.Monitor = api.MonitorOff
		d.IgnoredSeasons = []int64{1}
		for i := range d.States {
			d.States[i].Ignored = d.States[i].EpisodeID != choice.EpisodeID || choice.Mode == api.MonitorIgnore
		}
		json.NewEncoder(w).Encode(d)
	}))
	defer srv.Close()
	cl, err := client.New(connect.Code{URL: srv.URL, Token: "test"})
	if err != nil {
		t.Fatal(err)
	}
	a, show, _ := fileApp(cl, false)
	press := func(want api.MonitorChoice) {
		t.Helper()
		cmd := sendKeys(a, "m")
		if cmd == nil || sendKeys(a, "m") != nil {
			t.Fatal("m did not start exactly one change")
		}
		a.update(cmd())
		if len(requests) != 1 || <-requests != want {
			t.Fatalf("m did not send %+v", want)
		}
	}
	loading := newShow(show.sess, show.back, 42, "Harbor Precinct", "")
	if loading.key("m") != nil || loading.busy != "" || can(loading, "m") {
		t.Fatal("m acted before the show had loaded")
	}
	empty := harborDetail()
	empty.IgnoredSeasons = []int64{2}
	show.setDetail(empty)
	show.cursor = rowKey{season: 2}
	if label, ok := show.action("m", ""); !ok || label != "follow" || can(show, "s") || show.key("s") != nil {
		t.Fatal("an empty season rule must allow resuming, not searching")
	}
	show.setDetail(harborDetail())
	if !slices.Contains(show.rows(), show.cursor) {
		t.Fatal("resuming the empty season left its vanished row selected")
	}
	empty.Episodes = nil
	show.setDetail(empty)
	if cmd := sendKeys(a, "m"); cmd == nil {
		t.Fatal("cannot remove the only season rule without any episodes")
	} else {
		a.update(cmd())
		if len(requests) != 1 || <-requests != (api.MonitorChoice{Season: 2, Mode: api.MonitorFollow}) {
			t.Fatal("m did not resume the empty season")
		}
	}
	show.setDetail(api.SeriesDetail{})
	if cmd := sendKeys(a, "s"); cmd != nil {
		t.Fatal("searched a vanished season on an empty show")
	}
	show.setDetail(harborDetail())
	show.cursor = rowKey{season: 1}
	show.sess.folded[42][1] = true
	press(api.MonitorChoice{Season: 1, Mode: api.MonitorIgnore})
	if view := ansi.Strip(show.view(120, 36)); !strings.Contains(view, "Season 1 · ignored") {
		t.Fatalf("season rule hidden when folded:\n%s", view)
	}
	show.sess.folded[42][1] = false
	show.cursor = rowKey{season: 1, episode: 101}
	if label, ok := show.action("m", ""); !ok || label != "follow" || !can(show, "d") || !can(show, "s") {
		t.Fatal("ignored file must still offer follow show, delete and search")
	}
	press(api.MonitorChoice{EpisodeID: 101, Mode: api.MonitorFollow})
	if view := ansi.Strip(show.view(120, 36)); !strings.Contains(view, "1 exception") || !strings.Contains(view, "follows the show · off") {
		t.Fatalf("exception or show mode not shown:\n%s", view)
	}
	episode := newEpisode(show.sess, show, 101)
	episode.detail = &api.EpisodeDetail{File: harborFile("rev-1")}
	a.screen = episode
	press(api.MonitorChoice{EpisodeID: 101, Mode: api.MonitorIgnore})
	if !episode.detail.Ignored || episode.detail.File == nil || !can(episode, "s") || !can(episode, "d") {
		t.Fatal("ignoring the episode lost the file or manual actions")
	}
}
