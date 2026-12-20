package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sudokvn/garner/internal/api"
	"github.com/sudokvn/garner/internal/store"
)

// A season follows the show's default order, including after a refresh.
// Ignoring it must not discard files, download upgrades or override Off.
func TestSeasonMonitoring(t *testing.T) {
	ctx := t.Context()
	_, st, call := profileServer(t)
	now := time.Now()
	d, err := st.LoadSeries(ctx, 42)
	if err != nil {
		t.Fatal(err)
	}
	add := func(id int64, season, number int) {
		d.Episodes = append(d.Episodes, store.Episode{ID: id, Aired: "2020-01-01", Numbers: map[string]store.Position{
			"official": {Season: season, Number: number}, "dvd": {Season: 1, Number: int(id)},
		}})
		if err := st.UpdateSeries(ctx, d, false, now); err != nil {
			t.Fatal(err)
		}
	}
	add(101, 1, 1)
	add(102, 1, 2)
	add(201, 2, 1)
	if err := st.SetMonitor(ctx, 42, store.MonitorAll, now); err != nil {
		t.Fatal(err)
	}
	if err := st.SetEpisodeFile(ctx, store.EpisodeFile{EpisodeID: 101, Path: "/library/Pilot.mkv", Size: 42, Tier: "German 720p"}, 0, now); err != nil {
		t.Fatal(err)
	}
	change := func(body string, want int) api.SeriesDetail {
		t.Helper()
		code, reply := call(http.MethodPut, "/api/v1/series/42/monitor", body)
		var detail api.SeriesDetail
		if code != want || code == http.StatusOK && json.Unmarshal([]byte(reply), &detail) != nil {
			t.Fatalf("%s: %d %s, want %d", body, code, reply, want)
		}
		return detail
	}
	wanted := func(ids ...int64) {
		t.Helper()
		list, err := st.Wanted(ctx, now, store.Schedule{Upgrade: func(store.Series) (string, bool) { return "German 1080p", true }})
		var got []int64
		for _, w := range list {
			got = append(got, w.EpisodeID)
		}
		slices.Sort(got)
		if err != nil || !slices.Equal(got, ids) {
			t.Fatalf("wanted: %v, %v; want %v", got, err, ids)
		}
	}
	change(`{"season":1,"episode_id":101,"mode":"ignore"}`, 400)
	change(`{"season":1}`, 400)
	change(`{"season":9,"mode":"ignore"}`, 404)
	wanted(101, 102, 201)
	const ignore = `{"season":1,"mode":"ignore"}`
	const follow = `{"season":1,"mode":"follow"}`
	sh := change(ignore, 200)
	if !slices.Equal(sh.IgnoredSeasons, []int64{1}) || sh.Summary.Imported != 1 || sh.Summary.Aired != 2 || sh.Summary.Bytes != 42 {
		t.Fatalf("season or library totals: %v, %+v", sh.IgnoredSeasons, sh.Summary)
	}
	code, reply := call(http.MethodGet, "/api/v1/episodes/101", "")
	var detail api.EpisodeDetail
	if code != 200 || json.Unmarshal([]byte(reply), &detail) != nil || !detail.Ignored || detail.File == nil || detail.File.Size != 42 {
		t.Fatalf("ignored file: %d %s", code, reply)
	}
	if _, err := st.StartDownload(ctx, store.Download{EpisodeID: 101, Title: "Harbor.Precinct.S01E01.German.1080p.WEB-GRP"}, now); !errors.Is(err, store.ErrIgnored) {
		t.Fatalf("upgrade started after ignoring an existing file: %v", err)
	}
	add(103, 1, 3)
	wanted(201)
	if missing, err := st.Missing(ctx, now, 42); err != nil || len(missing) != 1 || missing[0].EpisodeID != 201 {
		t.Fatalf("missing: %+v, %v", missing, err)
	}
	if _, err := st.StartDownload(ctx, store.Download{EpisodeID: 201, Episodes: []int64{201, 103}}, now); !errors.Is(err, store.ErrIgnored) {
		t.Fatalf("pack covers newly listed ignored episode: %v", err)
	}
	sh = change(`{"episode_id":102,"mode":"follow"}`, 200)
	if sh.Summary.Aired != 3 || !slices.Equal(sh.IgnoredSeasons, []int64{1}) {
		t.Fatalf("exception changed the season or counted ignored gaps: %+v", sh.Summary)
	}
	for _, st := range sh.States {
		if st.Ignored != (st.EpisodeID == 101 || st.EpisodeID == 103) {
			t.Errorf("unexpected ignore state: %+v", st)
		}
	}
	add(104, 1, 4)
	wanted(102, 201)
	change(follow, 200)
	wanted(101, 102, 103, 104, 201)
	change(`{"episode_id":101,"mode":"ignore"}`, 200)
	change(ignore, 200)
	wanted(201) // the exception for 102 ended with the old season rule
	change(follow, 200)
	wanted(102, 103, 104, 201) // 101 still has its own ignore
	for _, mode := range []string{store.MonitorOff, store.MonitorNew} {
		if err := st.SetMonitor(ctx, 42, mode, now); err != nil {
			t.Fatal(err)
		}
		change(ignore, 200)
		change(`{"episode_id":101,"mode":"follow"}`, 200)
		change(follow, 200)
		wanted()
	}
	// A catalogue change can leave an ignored season without any rows.
	// The user must still be able to remove the rule before it fills again.
	change(`{"season":2,"mode":"ignore"}`, 200)
	d.Series.DefaultOrder = "dvd"
	if err := st.UpdateSeries(ctx, d, false, now); err != nil {
		t.Fatal(err)
	}
	change(`{"season":2,"mode":"follow"}`, 200)
	change(`{"season":2,"mode":"ignore"}`, 404)
	if _, err := st.StartDownload(ctx, store.Download{EpisodeID: 201, Episodes: []int64{201, 103}, Manual: true, Title: "Harbor.Precinct.S01-S02", Link: "x"}, now); err != nil {
		t.Fatal(err)
	}
	change(ignore, 409)
	if ignored, err := st.IgnoredEpisodes(ctx, 42); err != nil || len(ignored) != 0 {
		t.Fatalf("busy season changed: %v, %v", ignored, err)
	}
}
