package tui

import (
	"cmp"
	"context"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/sudokvn/garner/internal/api"
	"github.com/sudokvn/garner/internal/client"
)

// Delete file is the question d asks before it deletes one episode's file,
// on the Show screen and the Episode screen. It never acts on a season, on
// an episode without a file or on one a download runs for.

// fileTarget is the file a delete question is about, as it stood when d
// was pressed. The answer acts on this episode and this revision of its
// file, wherever the cursor is and whatever has loaded since.
type fileTarget struct {
	episodeID int64
	identity  string // the file on disk when the question opened
	revision  string // the server's name for the file as the user saw it
	show      string
	label     string // such as "S01E02"
	title     string
	size      int64
}

// fileQuestion is the delete question; choice 0 is Cancel.
type fileQuestion struct {
	open   bool
	target fileTarget
	choice int
}

// fileAnswers are the question's answers. Cancel, the safe one, comes
// first and is preselected.
var fileAnswers = []string{"Cancel", "Delete", "Delete and ignore"}

type (
	// The Show screen asks about just this file, not every file of a show.
	fileCheckedMsg struct {
		target fileTarget
		file   *api.EpisodeFile
		err    error
	}
	// fileDeletedMsg is the server's answer to deleting an episode's file.
	fileDeletedMsg struct {
		target  fileTarget
		ignore  bool
		deleted api.Deleted
		err     error
	}
	// libraryStaleMsg asks the app to load the library again, for its
	// counts and sizes, from a screen above it.
	libraryStaleMsg struct{}
)

// deletable reports whether an episode has a file d may delete: a file
// garner manages, with nothing running for the episode.
func deletable(st api.EpisodeStatus) bool {
	if st.FileRevision == "" {
		return false
	}
	switch st.State {
	case api.EpisodeDownloading, api.EpisodeProcessing, api.EpisodeImporting:
		return false
	}
	return st.Download == nil || !st.Download.Active()
}

// rowFile is the file of an episode as the show reports it, when d may
// delete it.
func rowFile(show string, e episodeRow) (fileTarget, bool) {
	if !deletable(e.status) {
		return fileTarget{}, false
	}
	return fileTarget{
		episodeID: e.episode.ID,
		revision:  e.status.FileRevision,
		show:      clean(show),
		label:     episodeLabel(e),
		title:     clean(cmp.Or(e.episode.NameEng, e.episode.Name)),
		size:      e.status.Size,
	}, true
}

// ask opens the question about a file, on Cancel.
func (q *fileQuestion) ask(t fileTarget) { *q = fileQuestion{open: true, target: t} }

// still reports whether the question's file is the one the screen has now:
// the same episode's, in the same revision, and still free to delete.
func (q fileQuestion) still(now fileTarget, ok bool) bool {
	return ok && now.episodeID == q.target.episodeID && now.revision == q.target.revision &&
		(now.identity == "" || now.identity == q.target.identity)
}

// key moves the choice or answers the question, which then closes. remove
// says to delete the file, ignore to keep the monitor off the episode too.
func (q *fileQuestion) key(key string) (remove, ignore bool) {
	switch key {
	case "esc":
		q.open = false
	case "h", "left", "k", "up", "shift+tab":
		q.choice = max(0, q.choice-1)
	case "l", "right", "j", "down", "tab":
		q.choice = min(len(fileAnswers)-1, q.choice+1)
	case "enter":
		q.open = false
		return q.choice > 0, q.choice == 2
	}
	return false, false
}

// lines is the overlay for a screen width cells wide: the file it is
// about, what each answer does and the answers. What an answer does is
// wrapped, never cut, and on a narrow screen the answers stand one under
// the other, so each shows in full.
func (q fileQuestion) lines(width int) []string {
	t := q.target
	about := []string{t.show, strings.TrimSpace(t.label + " " + t.title)}
	if sz := size(t.size); sz != "" {
		about = append(about, sz)
	}
	const labelWidth = len("Delete and ignore") + 2
	// The box's borders and padding take 6 cells.
	room := max(20, min(72, width-6))
	narrow := room-labelWidth < 30
	wrap := func(style lipgloss.Style, text string, room int) []string {
		var out []string
		for _, l := range wrapAfter(text, " ", room) {
			out = append(out, style.Render(strings.TrimRight(l, " ")))
		}
		return out
	}
	means := func(label, text string) []string {
		if narrow {
			// The answer's name, then what it does under it.
			return append([]string{sNormal.Render(label)}, wrap(sMuted, text, room)...)
		}
		out := wrap(sMuted, text, room-labelWidth)
		for i, l := range out {
			out[i] = pad("", labelWidth) + l
			if i == 0 {
				out[i] = sNormal.Render(pad(label, labelWidth)) + l
			}
		}
		return out
	}
	lines := []string{gFailed + " " + sBold.Render("Delete the file of "+t.label+"?"), ""}
	lines = append(lines, wrap(sNormal, strings.Join(about, " · "), room)...)
	lines = append(lines, "")
	lines = append(lines, means(fileAnswers[1], "removes the file and its subtitles from the library; garner may download the episode again under the show and season rules")...)
	lines = append(lines, means(fileAnswers[2], "removes them too; garner then leaves the episode alone until you download a release by hand")...)
	row := make([]string, len(fileAnswers))
	for i, a := range fileAnswers {
		row[i] = choice(a, i == q.choice)
	}
	if !narrow {
		row = []string{strings.Join(row, "   ")}
	}
	lines = append(append(lines, ""), row...)
	return append(lines, "", keyBar("h l", "choose", "enter", "ok", "esc", "cancel"))
}

// fileChanged says why a question closed without deleting anything.
func fileChanged(t fileTarget) string {
	return gWaiting + " " + sNormal.Render("The file of "+t.label+" changed, so nothing was deleted.")
}

// checkEpisodeFile gets the identity on disk before asking for confirmation.
func checkEpisodeFile(cl *client.Client, t fileTarget) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		d, err := cl.Episode(ctx, t.episodeID)
		return fileCheckedMsg{t, d.File, err}
	}
}

// deleteEpisodeFile asks the server to delete the question's file: the
// episode and revision it was asked about.
func deleteEpisodeFile(cl *client.Client, t fileTarget, ignore bool) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		deleted, err := cl.DeleteEpisodeFile(ctx, t.episodeID, api.DeleteEpisodeFile{Revision: t.revision, Identity: t.identity, Ignore: ignore})
		return fileDeletedMsg{t, ignore, deleted, err}
	}
}

// reportFileDeleted says in the bottom line what deleting did, and never
// that a file was deleted when it was not. The server's sentences are
// shown as they are: with no file removed, its problem says that garner
// will try again.
func reportFileDeleted(msg fileDeletedMsg, f *flash) {
	d, label, problem := msg.deleted, msg.target.label, ""
	if len(d.Problems) > 0 {
		problem = clean(d.Problems[0])
	}
	var text string
	switch {
	case msg.err != nil:
		f.stay(gFailed + " " + sRed.Render("Could not delete the file of "+label+": "+clean(msg.err.Error())))
		return
	case d.Files == 0 && problem != "":
		f.stay(gFailed + " " + sRed.Render(problem))
		return
	case d.Files == 0:
		// Nothing was left to remove; the server only cleared its record.
		text = "The file of " + label + " was already gone"
	case d.Files == 1:
		text = "Deleted the file of " + label
	default:
		text = "Deleted " + plural(d.Files, "file") + " of " + label
	}
	if sz := size(d.Bytes); sz != "" {
		text += ", " + sz
	}
	if msg.ignore {
		text += " · garner ignores the episode now"
	}
	if problem != "" {
		f.stay(gFailed + " " + sNormal.Render(text+"; ") + sRed.Render(problem))
		return
	}
	f.info(gDone + " " + sNormal.Render(text))
}

// refreshLibrary loads the library again behind the screen in front.
func refreshLibrary() tea.Msg { return libraryStaleMsg{} }

// ignoredNote says on the Episode screen what ignoring an episode means.
const ignoredNote = "no automatic downloads or upgrades; m follows the show again, s searches"

// withIgnored adds to an episode's state that the monitor ignores it:
// before the state of a missing episode, so a narrow column keeps it, and
// after a pipeline strip.
func withIgnored(parts []part, after bool) []part {
	switch {
	case len(parts) == 0:
		return []part{{"ignored", sMuted}}
	case after:
		return append(parts, part{" · ignored", sMuted})
	}
	return append([]part{{"ignored · ", sMuted}}, parts...)
}
