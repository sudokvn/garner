package tui

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/sudokvn/garner/internal/api"
	"github.com/sudokvn/garner/internal/client"
)

// Show lists a show's episodes by season.

type (
	seriesMsg struct {
		from   *showScreen
		detail api.SeriesDetail
		err    error
	}
)

type showScreen struct {
	sess    *session
	back    screen
	id      int64
	name    string
	detail  *api.SeriesDetail
	err     error
	loading bool
	dirty   bool
	// cursor is the selected row: a season header (episode 0) or an
	// episode.
	cursor rowKey
	placed bool // the cursor was set once; the Specials header is the zero key
	offset int
	page   int
	flash  flash
	keys   listKeys
	// asking is the question before searching every missing episode;
	// choice 1 is Search.
	asking bool
	choice int
	// files reports the files garner took over when the show was added.
	files filesPrompt
	// deleting is the question before deleting an episode's file; busy
	// says what runs after its answer, such as "Deleting the file of
	// S01E02…".
	deleting fileQuestion
	busy     string
}

type rowKey struct {
	season  int
	episode int64
}

// season is one season of the show's default order; number 0 holds the
// specials and episodes the order does not place.
type season struct {
	ignored  bool
	number   int
	episodes []episodeRow
}

type episodeRow struct {
	episode api.Episode
	pos     api.Position
	status  api.EpisodeStatus
	// absolute is the anime episode's number among all regular episodes,
	// as groups that number a whole show write it, such as E059; 0 when it
	// is pos's number anyway or the show is not an anime.
	absolute int
}

func newShow(sess *session, back screen, id int64, name, message string) *showScreen {
	s := &showScreen{sess: sess, back: back, id: id, name: name, page: 20}
	if message != "" {
		s.flash.info(message)
	}
	return s
}

func (s *showScreen) init() tea.Cmd { return s.reload() }

func (s *showScreen) reload() tea.Cmd {
	if s.loading {
		s.dirty = true
		return nil
	}
	s.loading = true
	cl, id := s.sess.client, s.id
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		d, err := cl.Series(ctx, id)
		return seriesMsg{s, d, err}
	}
}

func (s *showScreen) update(msg tea.Msg) (screen, tea.Cmd) {
	switch msg := msg.(type) {
	case seriesMsg:
		if msg.from != s {
			return s, nil
		}
		s.loading = false
		switch {
		case errors.Is(msg.err, client.ErrUnauthorized):
			return s, func() tea.Msg { return disconnectedMsg{errRevoked} }
		case msg.err != nil:
			s.err = msg.err
		default:
			s.err = nil
			s.setDetail(msg.detail)
			// The delete question is about the file as it was asked; a file
			// that changed since takes the question with it.
			if t := s.deleting.target; s.deleting.open && !s.deleting.still(s.file(t.episodeID)) {
				s.deleting.open = false
				s.flash.stay(fileChanged(t))
			}
		}
		if s.dirty {
			s.dirty = false
			return s, s.reload()
		}
		if s.detail != nil {
			var waiting []*api.Download
			for _, st := range s.detail.States {
				waiting = append(waiting, st.Download)
			}
			return s, redrawWhenSlow(waiting...)
		}
	case eventMsg:
		switch msg.Type {
		case client.EventConnected, api.EventSearchFinished, api.EventSeriesUpdated, api.EventProfilesUpdated:
			// A changed profile changes the show's rules and its details page.
			return s, s.reload()
		case api.EventDownloadUpdated:
			var d api.Download
			if json.Unmarshal(msg.Data, &d) != nil || s.holds(d.EpisodeID) {
				return s, s.reload()
			}
		case api.EventSeriesDeleted:
			var deleted api.SeriesChanged
			if json.Unmarshal(msg.Data, &deleted) == nil && deleted.ID == s.id {
				return s, func() tea.Msg { return switchMsg{s.back} }
			}
		case api.EventSeriesSearch:
			var p api.ShowProgress
			if json.Unmarshal(msg.Data, &p) == nil {
				return s, s.progressed(p)
			}
		}
	case searchShowMsg:
		if msg.from == s {
			return s, s.searched(msg)
		}
	case renamedMsg:
		reportRenamed(msg, &s.flash)
		return s, s.reload()
	case monitoringMsg:
		if msg.from == s {
			s.busy = ""
			return s, s.monitoringChanged(msg, &s.flash)
		}
	case fileCheckedMsg:
		s.busy = ""
		t := msg.target
		now, ok := s.file(t.episodeID)
		switch {
		case errors.Is(msg.err, client.ErrUnauthorized):
			return s, func() tea.Msg { return disconnectedMsg{errRevoked} }
		case msg.err != nil:
			s.flash.stay(gFailed + " " + sRed.Render(clean(msg.err.Error())))
		case !ok || now.revision != t.revision || msg.file == nil || msg.file.Revision != t.revision:
			s.flash.stay(fileChanged(t))
			return s, s.reload()
		case msg.file.Identity == "":
			s.flash.stay(gFailed + " " + sRed.Render("garner could not check the file. Check the library mount and permissions."))
		default:
			t.identity = msg.file.Identity
			s.deleting.ask(t)
		}
		return s, nil
	case fileDeletedMsg:
		s.busy = ""
		if errors.Is(msg.err, client.ErrUnauthorized) {
			return s, func() tea.Msg { return disconnectedMsg{errRevoked} }
		}
		reportFileDeleted(msg, &s.flash)
		// Also after a refusal: the file is not what the show said it was.
		return s, tea.Batch(s.reload(), refreshLibrary)
	case tea.KeyPressMsg:
		switch {
		case s.busy != "":
			return s, nil
		case s.deleting.open:
			return s, s.deleteKey(msg.String())
		case s.files.open:
			if s.files.key(msg.String()) {
				s.flash.stay(sMuted.Render("Renaming and moving " + plural(s.files.result.Renamable, "file") + "…"))
				return s, renameFiles(s.sess.client, s.id)
			}
			return s, nil
		case s.asking:
			return s, s.searchKey(msg.String())
		}
		return s, s.key(msg.String())
	}
	return s, nil
}

// holds reports whether an episode belongs to the show, or the show is not
// loaded yet.
func (s *showScreen) holds(episodeID int64) bool {
	if s.detail == nil {
		return true
	}
	return slices.ContainsFunc(s.detail.Episodes, func(e api.Episode) bool { return e.ID == episodeID })
}

func (s *showScreen) setDetail(d api.SeriesDetail) {
	s.detail = &d
	s.name = cmp.Or(d.Series.NameEng, d.Series.Name)
	if s.sess.folded == nil {
		s.sess.folded = map[int64]map[int]bool{}
	}
	if _, remembered := s.sess.folded[s.id]; !remembered {
		s.sess.folded[s.id] = s.initialFolding()
	}
	// Removing an empty season rule removes its row. Repair the selection
	// before the next key, even if the screen hasn't redrawn yet.
	rows := s.rows()
	if len(rows) == 0 {
		s.cursor = rowKey{}
	} else if !s.placed || !slices.Contains(rows, s.cursor) {
		s.cursor = rows[0]
	}
	s.placed = true
}

// initialFolding unfolds one season of a show with several: the season of
// the most urgent episode that needs something, or the newest season. The
// cursor starts on that episode, or on the season.
func (s *showScreen) initialFolding() map[int]bool {
	seasons := s.seasons()
	folded := map[int]bool{}
	if len(seasons) == 0 {
		return folded
	}
	open, rank := seasons[0].number, 99
	s.cursor = rowKey{season: open}
	for _, se := range seasons {
		for _, e := range se.episodes {
			// Up to waiting and not searched: what needs something.
			if r, ok := stateRank[e.status.State]; ok && r <= stateRank[api.EpisodeNotSearched] && r < rank {
				open, rank = se.number, r
				s.cursor = rowKey{se.number, e.episode.ID}
			}
		}
	}
	if len(seasons) > 1 {
		for _, se := range seasons {
			folded[se.number] = se.number != open
		}
	}
	s.placed = true
	return folded
}

// seasons groups the episodes by season of the show's default order:
// regular seasons newest first, then the specials; episodes newest first.
func (s *showScreen) seasons() []season {
	if s.detail == nil {
		return nil
	}
	states := make(map[int64]api.EpisodeStatus, len(s.detail.States))
	for _, st := range s.detail.States {
		states[st.EpisodeID] = st
	}
	order := s.detail.Series.DefaultOrder
	numbers := absoluteNumbers(s.detail)
	bySeason := map[int]*season{}
	// Keep the rule accessible even when a catalogue refresh temporarily
	// leaves the season empty.
	for _, n := range s.detail.IgnoredSeasons {
		bySeason[int(n)] = &season{number: int(n), ignored: true}
	}
	for _, e := range s.detail.Episodes {
		pos, ok := e.Numbers[order]
		if !ok {
			pos = api.Position{}
		}
		se := bySeason[pos.Season]
		if se == nil {
			se = &season{number: pos.Season}
			bySeason[pos.Season] = se
		}
		se.episodes = append(se.episodes, episodeRow{episode: e, pos: pos, status: states[e.ID], absolute: differing(numbers, e.ID, pos)})
	}
	out := make([]season, 0, len(bySeason))
	for _, se := range bySeason {
		// Newest first, like the seasons.
		slices.SortStableFunc(se.episodes, func(a, b episodeRow) int {
			return cmp.Or(cmp.Compare(b.pos.Number, a.pos.Number), cmp.Compare(b.episode.Aired, a.episode.Aired))
		})
		out = append(out, *se)
	}
	slices.SortFunc(out, func(a, b season) int {
		switch {
		case a.number == 0:
			return 1
		case b.number == 0:
			return -1
		}
		return cmp.Compare(b.number, a.number)
	})
	return out
}

// emptySeason is a season rule that currently has no episodes to show.
func (s *showScreen) emptySeason() bool {
	if s.cursor.episode != 0 || s.detail == nil || !slices.Contains(s.detail.IgnoredSeasons, int64(s.cursor.season)) {
		return false
	}
	return !slices.ContainsFunc(s.detail.Episodes, func(e api.Episode) bool {
		return e.Numbers[s.detail.Series.DefaultOrder].Season == s.cursor.season
	})
}

// gap is a blank display line between seasons; the cursor never rests
// on it.
var gap = rowKey{season: -1, episode: -1}

// lines are the display lines: every season header, the episodes of
// unfolded seasons, and a blank line after each unfolded season.
func (s *showScreen) lines() []rowKey {
	var lines []rowKey
	folded := s.sess.folded[s.id]
	seasons := s.seasons()
	for i, se := range seasons {
		lines = append(lines, rowKey{season: se.number})
		if folded[se.number] {
			continue
		}
		for _, e := range se.episodes {
			lines = append(lines, rowKey{se.number, e.episode.ID})
		}
		if i < len(seasons)-1 {
			lines = append(lines, gap)
		}
	}
	return lines
}

// rows are the lines the cursor can rest on.
func (s *showScreen) rows() []rowKey {
	return slices.DeleteFunc(s.lines(), func(k rowKey) bool { return k == gap })
}

func (s *showScreen) key(key string) tea.Cmd {
	s.flash.clear()
	if s.keys.key(key, s.page, s.move) {
		return nil
	}
	folded := s.sess.folded[s.id]
	switch key {
	case "esc":
		return func() tea.Msg { return switchMsg{s.back} }
	case "h", "left":
		if folded != nil {
			folded[s.cursor.season] = true
			s.cursor.episode = 0
		}
	case "l", "right":
		if folded != nil {
			folded[s.cursor.season] = false
		}
	case "tab", "shift+tab":
		s.jumpSeason(key == "tab")
	case "enter":
		if s.cursor.episode == 0 && folded != nil && !s.emptySeason() {
			folded[s.cursor.season] = !folded[s.cursor.season]
		} else if e, ok := s.cursorEpisode(); ok {
			return s.open(e)
		}
	case "s":
		if !can(s, "s") {
			return nil
		}
		var next screen
		switch e, ok := s.cursorEpisode(); {
		case ok:
			next = newReleases(s.sess, s, e, true)
		case s.cursor.season == 0:
			s.flash.info(sMuted.Render("Specials come one by one; search them on their own row."))
			return nil
		default:
			next = newSeasonReleases(s.sess, s, s.cursor.season)
		}
		return func() tea.Msg { return switchMsg{next} }
	case "S":
		s.askSearch()
	case "m":
		return s.changeMonitoring(s.cursor, &s.busy)
	case "d":
		if t, ok := s.fileTarget(); ok {
			s.busy = "Checking the file of " + t.label + "…"
			return checkEpisodeFile(s.sess.client, t)
		}
	case "i":
		if s.detail != nil {
			next := newShowDetails(s.sess, s, s)
			return func() tea.Msg { return switchMsg{next} }
		}
	}
	return nil
}

func (s *showScreen) move(n int) {
	rows := s.rows()
	if len(rows) == 0 {
		return
	}
	i := max(0, slices.Index(rows, s.cursor))
	s.cursor = rows[min(len(rows)-1, max(0, i+n))]
}

func (s *showScreen) jumpSeason(forward bool) {
	seasons := s.seasons()
	i := slices.IndexFunc(seasons, func(se season) bool { return se.number == s.cursor.season })
	switch {
	case i < 0:
		return
	case forward:
		i = (i + 1) % len(seasons)
	case s.cursor.episode == 0:
		i = (i + len(seasons) - 1) % len(seasons)
	}
	s.cursor = rowKey{season: seasons[i].number}
}

func (s *showScreen) cursorEpisode() (episodeRow, bool) {
	for _, se := range s.seasons() {
		for _, e := range se.episodes {
			if se.number == s.cursor.season && e.episode.ID == s.cursor.episode {
				return e, true
			}
		}
	}
	return episodeRow{}, false
}

// episode is one of the show's episodes as the screen has it.
func (s *showScreen) episode(id int64) (episodeRow, bool) {
	for _, se := range s.seasons() {
		for _, e := range se.episodes {
			if e.episode.ID == id {
				return e, true
			}
		}
	}
	return episodeRow{}, false
}

// file is an episode's file when d may delete it: a file in the library
// that nothing runs for.
func (s *showScreen) file(episodeID int64) (fileTarget, bool) {
	e, ok := s.episode(episodeID)
	if !ok {
		return fileTarget{}, false
	}
	return rowFile(s.name, e)
}

// fileTarget is the file d deletes: that of the episode under the cursor.
// A season row has none.
func (s *showScreen) fileTarget() (fileTarget, bool) {
	e, ok := s.cursorEpisode()
	if !ok {
		return fileTarget{}, false
	}
	return rowFile(s.name, e)
}

// deleteKey handles the delete question. Its answer deletes the file the
// question was asked about, and only while the show still has that file.
func (s *showScreen) deleteKey(key string) tea.Cmd {
	remove, ignore := s.deleting.key(key)
	if !remove {
		return nil
	}
	t := s.deleting.target
	if !s.deleting.still(s.file(t.episodeID)) {
		s.flash.stay(fileChanged(t))
		return nil
	}
	s.busy = "Deleting the file of " + t.label + "…"
	return deleteEpisodeFile(s.sess.client, t, ignore)
}

func episodeLabel(e episodeRow) string {
	return fmt.Sprintf("S%02dE%02d", e.pos.Season, e.pos.Number)
}

// episodeCell is the episode's label in the table, with its absolute
// number when that differs, such as "S02E01 · 59".
func episodeCell(e episodeRow) string {
	if e.absolute > 0 {
		return fmt.Sprintf("%s · %d", episodeLabel(e), e.absolute)
	}
	return episodeLabel(e)
}

// absoluteNumbers are an anime's absolute episode numbers; nil for TV.
func absoluteNumbers(d *api.SeriesDetail) map[int64]int {
	if d.Series.Type != api.TypeAnime {
		return nil
	}
	return api.AbsoluteNumbers(d.Episodes)
}

// differing is an episode's absolute number when it differs from its
// number in the season, else 0.
func differing(numbers map[int64]int, id int64, pos api.Position) int {
	if n := numbers[id]; n != pos.Number && pos.Season > 0 {
		return n
	}
	return 0
}

const showTop = 6 // rows above the table: header, blank, facts, blank, column names, rule

func (s *showScreen) view(width, height int) string {
	var b strings.Builder
	b.WriteString(header(width, s.sess, "garner", "Library", clean(s.name)) + "\n\n")
	switch {
	case s.detail == nil && s.err != nil:
		b.WriteString("   " + gFailed + " " + sRed.Render(clean(s.err.Error())))
		return screenLayout(width, height, b.String(), keyBar("esc", "back"))
	case s.detail == nil:
		b.WriteString("   " + sMuted.Render("Loading "+clean(s.name)+"…"))
		return screenLayout(width, height, b.String(), keyBar("esc", "back"))
	}
	d := s.detail
	now := time.Now()
	b.WriteString(s.facts(now, width) + "\n\n")
	cols := showColumns(d, width)
	b.WriteString(cols.head() + "\n")
	b.WriteString("   " + sBorder.Render(strings.Repeat("─", max(0, width-6))) + "\n")

	seasons := map[int]season{}
	episodes := map[int64]episodeRow{}
	for _, se := range s.seasons() {
		seasons[se.number] = se
		for _, e := range se.episodes {
			episodes[e.episode.ID] = e
		}
	}
	folded := s.sess.folded[s.id]
	rows, lines := s.rows(), s.lines()
	if len(rows) > 0 && !slices.Contains(rows, s.cursor) {
		s.cursor = rows[0]
	}
	s.page = max(1, height-showTop-barHeight)
	// Scroll by display lines, so the cursor stays in view with the gaps.
	cursor := max(0, slices.Index(lines, s.cursor))
	s.offset = min(max(s.offset, cursor-s.page+1), cursor)
	for _, key := range lines[s.offset:min(len(lines), s.offset+s.page)] {
		switch {
		case key == gap:
			b.WriteString("\n")
		case key.episode == 0:
			se := seasons[key.season]
			b.WriteString(cols.seasonRow(se, folded[se.number], key == s.cursor) + "\n")
		default:
			b.WriteString(cols.episodeRow(episodes[key.episode], d, now, key == s.cursor) + "\n")
		}
	}
	page := screenLayout(width, height, b.String(), s.bottom())
	switch {
	case s.deleting.open:
		return overlay(page, s.deleting.lines(width), width, height)
	case s.files.open:
		return overlay(page, s.files.lines(clean(s.name)), width, height)
	case s.asking:
		return overlay(page, s.searchQuestion(), width, height)
	}
	return page
}

func (s *showScreen) facts(now time.Time, width int) string {
	d := s.detail
	typ := "TV"
	if d.Series.Type == api.TypeAnime {
		typ = "Anime"
	}
	st := status(d.Series.Status)
	if d.Summary.NextAired != "" {
		st += " · next episode " + day(d.Summary.NextAired, now)
	}
	episodes := fmt.Sprintf("%d of %d", d.Summary.Imported, d.Summary.Aired)
	if b := size(d.Summary.Bytes); b != "" {
		episodes += " · " + b
	}
	facts := []string{fact("Type", typ), fact("Status", st), fact("Episodes", episodes)}
	if f := searchFact(d.Searching); f != "" {
		facts = append(facts, f)
	}
	return factLines(width, facts...)
}

// action says which keys run on the row under the cursor, and what s
// searches there. enter opens an episode that aired; on a season row it
// folds the season, which h l do too, so it is no action of its own. A
// show without episodes has no row for either. d deletes the file of an
// episode in the library that nothing runs for, never a season's.
func (s *showScreen) action(key, label string) (string, bool) {
	if (key == "enter" || key == "s") && len(s.rows()) == 0 {
		return label, false
	}
	switch key {
	case "m":
		return s.monitorTarget(s.cursor).action()
	case "d":
		_, ok := s.fileTarget()
		return label, ok
	case "enter":
		switch s.enterLabel() {
		case "", "fold", "unfold":
			return label, false
		}
	case "s":
		if _, ok := s.cursorEpisode(); ok {
			return "new search", true
		}
		return "search season", !s.emptySeason() // for its packs
	}
	return label, true
}

func (s *showScreen) help() (string, []string) {
	return "Show", []string{
		"enter", "open the episode", "s", "search the episode, or the season for packs",
		"h l", "fold, unfold the season", "S", "search every missing episode and download",
		"tab", "next season", "i", "show details",
		"m", "ignore the episode or season, or follow the show again",
		"d", "delete the episode's file",
	}
}

func (s *showScreen) bottom() string {
	switch {
	case s.busy != "":
		return sMuted.Render(s.busy)
	case s.flash.text != "":
		return s.flash.text
	}
	search, row := s.action("s", "")
	enter := s.enterLabel()
	return joinKeys(
		keySlot("enter", enter, enter != "" && row, enterLabels...),
		keySlot("s", search, row, "new search", "search season"),
		monitorSlot(s.monitorTarget(s.cursor)),
		keySlot("d", "delete file", can(s, "d")),
		keyBar("S", "search missing", "h l", "fold", "tab", "season"),
		keyBar("i", "show details", "A", "activity", "?", "help", "esc", "back"),
	)
}

// open is enter on an episode. A missing one opens its releases: the last
// search's, or a new search when it was never searched. Any other opens the
// episode screen, which follows its download or shows its file.
func (s *showScreen) open(e episodeRow) tea.Cmd {
	var next screen
	switch e.status.State {
	case api.EpisodeNotSearched, api.EpisodeWaiting:
		next = newReleases(s.sess, s, e, e.status.State == api.EpisodeNotSearched)
	case api.EpisodeUpcoming:
		s.flash.info(sMuted.Render(episodeLabel(e) + " has not aired yet; s searches anyway."))
		return nil
	default:
		next = newEpisode(s.sess, s, e.episode.ID)
	}
	return func() tea.Msg { return switchMsg{next} }
}

// enterLabels are all that enterLabel says, so the key bar keeps their
// room.
var enterLabels = []string{"fold", "unfold", "search", "releases", "details"}

// enterLabel is what enter does on the cursor row, for the key bar: on a
// season row it folds or unfolds the season. Empty on an episode not aired
// yet, and on a show without episodes.
func (s *showScreen) enterLabel() string {
	e, ok := s.cursorEpisode()
	switch {
	case len(s.rows()) == 0 || s.emptySeason():
		return ""
	case !ok && s.cursor.episode == 0:
		switch folded := s.sess.folded[s.id]; {
		case folded == nil:
			return ""
		case folded[s.cursor.season]:
			return "unfold"
		}
		return "fold"
	case !ok, e.status.State == api.EpisodeUpcoming:
		return ""
	case e.status.State == api.EpisodeNotSearched:
		return "search"
	case e.status.State == api.EpisodeWaiting:
		return "releases"
	}
	return "details"
}

// showCols sizes the episode table: glyph, episode, title, aired, size,
// state.
type showCols struct {
	width, title int
	episode      int  // as wide as the widest label, such as "S02E01 · 59"
	absolute     bool // the labels show absolute numbers; they give way when narrow
	size         bool // the Size column, left out when narrow
	fits         bool // State keeps its room
}

const airedWidth = len("26 Sep 2026")

func showColumns(d *api.SeriesDetail, width int) showCols {
	title, wide := len("Title"), len("Episode")
	numbers := absoluteNumbers(d)
	for _, e := range d.Episodes {
		title = max(title, ansi.StringWidth(clean(cmp.Or(e.NameEng, e.Name))))
		pos := e.Numbers[d.Series.DefaultOrder]
		wide = max(wide, ansi.StringWidth(episodeCell(episodeRow{pos: pos, absolute: differing(numbers, e.ID, pos)})))
	}
	c := layoutShow(width, title, wide)
	// Narrow: the absolute numbers give way before the titles shrink; the
	// Releases screen still names them.
	if wide > len("Episode") && (!c.fits || c.title < min(title, minName)) {
		c = layoutShow(width, title, len("Episode"))
	}
	c.absolute = c.episode == wide && wide > len("Episode")
	return c
}

func layoutShow(width, title, episode int) showCols {
	c := showCols{width: width, title: title, episode: episode}
	// Margins and gaps: 3 + glyph 1 + 3 + episode + 3 + title + 3 +
	// aired + 3 + size 7 + 3 + state.
	fixed := 3 + 1 + 3 + c.episode + 3 + 3 + airedWidth + 3 + 7 + 3
	// Narrow: the titles keep room, State gives way, then Size goes.
	c.size = true
	state := 28
	if width-fixed-state < min(c.title, minName) {
		c.size, fixed, state = false, fixed-3-7, 20
	}
	c.title = max(10, min(c.title, 40, width-fixed-state))
	c.fits = width-fixed-c.title >= state
	return c
}

// label leaves out the absolute number when the table has no room for it.
func (c showCols) label(e episodeRow) episodeRow {
	if !c.absolute {
		e.absolute = 0
	}
	return e
}

func (c showCols) head() string {
	sz := ""
	if c.size {
		sz = sSubtle.Render(fit("Size", 7, true)) + "   "
	}
	return "   " + " " + "   " + sSubtle.Render(fit("Episode", c.episode, false)) + "   " + sSubtle.Render(fit("Title", c.title, false)) +
		"   " + sSubtle.Render(fit("Aired", airedWidth, false)) + "   " + sz + sSubtle.Render("State")
}

func (c showCols) seasonRow(se season, folded, selected bool) string {
	cur := cursor(selected)
	bg := cur.bg
	glyph, glyphStyle := seasonGlyph(se)
	name := "Season " + strconv.Itoa(se.number)
	if se.number == 0 {
		name = "Specials"
	}
	if se.ignored {
		name += " · ignored"
	}
	nameStyle := sBold
	if folded {
		nameStyle = sSubtle
	}
	line := cur.margin() + bg(glyphStyle).Render(glyph) + bg(lipgloss.NewStyle()).Render("   ") +
		bg(nameStyle).Render(name) + bg(lipgloss.NewStyle()).Render("   ") + bg(sMuted).Render(seasonCounts(se))
	return cur.fill(line, c.width)
}

func seasonCounts(se season) string {
	if len(se.episodes) == 0 {
		return "no episodes"
	}
	imported, aired, toCome, ignored := 0, 0, 0, 0
	for _, e := range se.episodes {
		if e.status.Ignored {
			ignored++
		}
		switch {
		// A file whose upgrade runs is still in the library.
		case e.status.State == api.EpisodeImported || e.status.Size > 0:
			imported++
			aired++
		case e.status.State == api.EpisodeUpcoming:
			toCome++
		case e.status.State != "":
			aired++
		}
	}
	if se.number == 0 {
		return fmt.Sprintf("%d of %d in the library", imported, len(se.episodes))
	}
	var parts []string
	if aired > 0 {
		parts = append(parts, fmt.Sprintf("%d of %d", imported, aired))
	}
	if toCome > 0 {
		parts = append(parts, fmt.Sprintf("%d to come", toCome))
	}
	if se.ignored && ignored < len(se.episodes) {
		parts = append(parts, plural(len(se.episodes)-ignored, "exception"))
	} else if !se.ignored && ignored > 0 {
		parts = append(parts, fmt.Sprintf("%d ignored", ignored))
	}
	return strings.Join(parts, " · ")
}

func (c showCols) episodeRow(e episodeRow, d *api.SeriesDetail, now time.Time, selected bool) string {
	cur := cursor(selected)
	bg := cur.bg
	st := e.status
	main := sNormal
	if st.State == api.EpisodeImported || st.State == "" {
		main = sSubtle
	}
	glyph, glyphStyle := episodeGlyph(st.State)
	aired := ""
	if t, err := time.Parse(time.DateOnly, e.episode.Aired); err == nil {
		aired = t.Format("2 Jan 2006")
	}
	gap := bg(lipgloss.NewStyle()).Render("   ")
	line := cur.margin() + bg(glyphStyle).Render(glyph) + gap +
		bg(main).Render(fit(episodeCell(c.label(e)), c.episode, false)) + gap +
		bg(main).Render(fit(clean(cmp.Or(e.episode.NameEng, e.episode.Name)), c.title, false)) + gap +
		bg(main).Render(fit(aired, airedWidth, false)) + gap
	if c.size {
		line += bg(main).Render(fit(size(st.Size), 7, true)) + gap
	}
	stateWidth := max(0, c.width-lipgloss.Width(line))
	return cur.fill(line+renderParts(episodeParts(e, d, now), stateWidth, bg), c.width)
}

// episodeParts describes an episode's state in the table, and says when
// the monitor ignores the episode.
func episodeParts(e episodeRow, d *api.SeriesDetail, now time.Time) []part {
	parts := rowParts(e, d, now)
	if st := e.status; st.Ignored {
		return withIgnored(parts, stripped(st.State, st.Download))
	}
	return parts
}

func rowParts(e episodeRow, d *api.SeriesDetail, now time.Time) []part {
	st := e.status
	switch st.State {
	case api.EpisodeImported:
		return importedParts(st, d.Best)
	case api.EpisodeUpcoming:
		if e.episode.Aired == "" || e.episode.Aired != d.Summary.NextAired {
			return nil
		}
		t, err := time.ParseInLocation(time.DateOnly, e.episode.Aired, time.Local)
		if err != nil {
			return nil
		}
		today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
		switch days := int(t.Sub(today).Hours()/24 + 0.5); days {
		case 0:
			return []part{{"airs today", sMuted}}
		case 1:
			return []part{{"airs tomorrow", sMuted}}
		default:
			return []part{{"airs in " + strconv.Itoa(days) + " days", sMuted}}
		}
	}
	attempts := st.Attempts
	if st.Download != nil && st.Download.EpisodeID != st.EpisodeID {
		// Another episode's pack: the episode's own attempts do not number it.
		attempts = 0
	}
	return stripParts("", st.State, st.Download, st.Summary, st.NextRetry, attempts, now)
}

// importedParts describes a file in the library: what the file check found
// in it, amber when that falls short of the profile's first preference,
// and whether its release was chosen by hand. A file garner took over was
// never checked; it shows the preference its release name met.
func importedParts(st api.EpisodeStatus, best string) []part {
	label, short := clean(st.Tier), st.Tier != best
	if st.Check != nil {
		label, short = foundTier(st.Check), !meets(st.Check, best)
	}
	if label == "" {
		label, short = "in the library", false
	}
	style := sSubtle
	if short {
		// Below the first preference: an upgrade may come.
		style = sAmber
	}
	parts := []part{{label, style}}
	if st.ChosenByHand {
		parts = append(parts, part{" · chosen by hand", sSubtle})
	}
	return parts
}

func episodeGlyph(state api.EpisodeState) (string, lipgloss.Style) {
	switch state {
	case api.EpisodeImported:
		return "✓", sMint
	case api.EpisodeFailed:
		return "✗", sRed
	case api.EpisodeAttention:
		return "▲", sAmber
	case api.EpisodeDownloading:
		return "◐", sAmber
	case api.EpisodeProcessing, api.EpisodeImporting:
		return "●", sAmber
	case api.EpisodeWaiting, api.EpisodeNotSearched:
		return "○", sSubtle
	case api.EpisodeUpcoming:
		return "·", sSubtle
	}
	return " ", sSubtle
}

// seasonGlyph is the glyph of the season's most urgent episode, or ✓ when
// every episode that counts is in the library.
func seasonGlyph(se season) (string, lipgloss.Style) {
	var best api.EpisodeState
	rank := 99
	for _, e := range se.episodes {
		if r, ok := stateRank[e.status.State]; ok && r < rank {
			best, rank = e.status.State, r
		}
	}
	if best == "" {
		for _, e := range se.episodes {
			if e.status.State == api.EpisodeImported {
				return episodeGlyph(api.EpisodeImported)
			}
		}
	}
	return episodeGlyph(best)
}

func (s *showScreen) flashed() *flash { return &s.flash }

// captures: the search question takes every key, ? and A included.
func (s *showScreen) captures() bool {
	return s.asking || s.files.open || s.deleting.open || s.busy != ""
}
