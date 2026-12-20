package tui

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/sudokvn/garner/internal/api"
	"github.com/sudokvn/garner/internal/client"
)

// A row can opt out of the show's monitor mode, never broaden it. The
// season key acts on its rule, not on how many episodes happen to be
// ignored today: one episode can follow an otherwise ignored season.
type monitorTarget struct {
	choice api.MonitorChoice
	name   string
}

func (s *showScreen) monitorTarget(row rowKey) monitorTarget {
	if row.episode != 0 {
		if e, ok := s.episode(row.episode); ok {
			return monitorTarget{api.MonitorChoice{EpisodeID: row.episode, Mode: nextMode(e.status.Ignored)}, episodeLabel(e)}
		}
	} else if row.season > 0 && slices.Contains(s.rows(), row) {
		ignored := slices.Contains(s.detail.IgnoredSeasons, int64(row.season))
		return monitorTarget{api.MonitorChoice{Season: int64(row.season), Mode: nextMode(ignored)}, "Season " + strconv.Itoa(row.season)}
	}
	return monitorTarget{}
}

func nextMode(ignored bool) string {
	if ignored {
		return api.MonitorFollow
	}
	return api.MonitorIgnore
}

func (t monitorTarget) action() (string, bool) {
	if t.choice.Mode == api.MonitorFollow {
		return "follow", true
	}
	return "ignore", t.name != ""
}

func monitorSlot(t monitorTarget) string {
	label, on := t.action()
	return keySlot("m", label, on, "ignore", "follow")
}

type monitoringMsg struct {
	from   *showScreen
	target monitorTarget
	detail api.SeriesDetail
	err    error
}

func (s *showScreen) changeMonitoring(row rowKey, busy *string) tea.Cmd {
	t := s.monitorTarget(row)
	if t.name == "" {
		return nil
	}
	*busy = "Changing monitoring for " + t.name + "…"
	cl, id := s.sess.client, s.id
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		d, err := cl.SetMonitoring(ctx, id, t.choice)
		return monitoringMsg{s, t, d, err}
	}
}

func (s *showScreen) monitoringChanged(msg monitoringMsg, f *flash) tea.Cmd {
	if errors.Is(msg.err, client.ErrUnauthorized) {
		return func() tea.Msg { return disconnectedMsg{errRevoked} }
	}
	if msg.err != nil {
		f.stay(gFailed + " " + sRed.Render(clean(msg.err.Error())))
		return s.reload()
	}
	s.setDetail(msg.detail)
	if s.loading {
		s.dirty = true // a request made before the change may still arrive
	}
	text := msg.target.name + " ignored"
	if msg.target.choice.Mode == api.MonitorFollow {
		text = msg.target.name + " follows the show · " + monitorLabel(msg.detail.Series.Monitor)
	}
	f.info(gDone + " " + sNormal.Render(text))
	return refreshLibrary
}

// The monitor question asks which of a show's episodes garner gets on its
// own, when adding a show and on its details page.

// monitorModes are the choices, the default first, as the server names them.
var monitorModes = []struct{ mode, label, means string }{
	{api.MonitorNew, "new episodes", "those that air from today on"},
	{api.MonitorAll, "all missing", "every aired episode not in the library"},
	{api.MonitorOff, "off", "none; only what you search for"},
}

// monitorLabel names a show's mode, such as "new episodes".
func monitorLabel(mode string) string {
	if i := monitorIndex(mode); i >= 0 {
		return monitorModes[i].label
	}
	return mode
}

func monitorIndex(mode string) int {
	return slices.IndexFunc(monitorModes, func(m struct{ mode, label, means string }) bool { return m.mode == mode })
}

// monitorKey moves the choice in the monitor question with keys or answers
// it. done closes the question; mode is the answer, empty when cancelled.
func monitorKey(key string, keys *listKeys, chosen *int) (done bool, mode string) {
	last := len(monitorModes) - 1
	if keys.key(key, len(monitorModes), func(n int) { *chosen = min(last, max(0, *chosen+n)) }) {
		return false, ""
	}
	switch key {
	case "esc":
		return true, ""
	case "shift+tab":
		*chosen = max(0, *chosen-1)
	case "tab":
		*chosen = min(last, *chosen+1)
	case "enter":
		return true, monitorModes[*chosen].mode
	}
	return false, ""
}

// monitorQuestion is the overlay: title such as "Add Stromberg", the
// choices, a note when the monitor does not run, and its keys with ok, the
// enter key's action.
func monitorQuestion(title string, chosen int, off, ok string) []string {
	lines := []string{sBold.Render(title), sMuted.Render("Which episodes should garner get on its own?"), ""}
	width := 0
	for _, m := range monitorModes {
		width = max(width, len(m.label))
	}
	for i, m := range monitorModes {
		lines = append(lines, cursor(i == chosen).option(sNormal, pad(m.label, width)+"   "+m.means+" "))
	}
	if off != "" {
		lines = append(lines, "", sMuted.Render("The monitor is "+clean(off)+";"), sMuted.Render("this applies once it runs."))
	}
	return append(lines, "", keyBar("j k", "choose", "enter", ok, "esc", "cancel"))
}
