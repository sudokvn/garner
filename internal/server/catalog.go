package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sudokvn/garner/internal/api"
	"github.com/sudokvn/garner/internal/catalog"
	"github.com/sudokvn/garner/internal/importer"
	"github.com/sudokvn/garner/internal/selection"
	"github.com/sudokvn/garner/internal/store"
)

func (s *Server) catalogRoutes(mux router) {
	mux.Handle("GET /api/v1/search", s.needCatalog(s.handleFindShows))
	mux.Handle("GET /api/v1/search/{tvdb_id}", s.needCatalog(s.handlePreview))
	mux.Handle("GET /api/v1/series", s.needCatalog(s.handleListSeries))
	mux.Handle("POST /api/v1/series", s.needCatalog(s.handleAddSeries))
	mux.Handle("GET /api/v1/series/{id}", s.needCatalog(s.handleGetSeries))
	mux.Handle("PATCH /api/v1/series/{id}", http.HandlerFunc(s.handleUpdateSeries))
	mux.Handle("PUT /api/v1/series/{id}/monitor", http.HandlerFunc(s.handleSetMonitoring))
	mux.Handle("POST /api/v1/series/{id}/refresh", s.needCatalog(s.handleRefreshSeries))
	mux.Handle("DELETE /api/v1/series/{id}", http.HandlerFunc(s.handleDeleteSeries))
}

func (s *Server) needCatalog(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.catalog == nil {
			writeError(w, http.StatusServiceUnavailable, "the catalogue needs TVDB access: set TVDB_API_KEY")
			return
		}
		h(w, r)
	})
}

// handleFindShows finds shows on TVDB to add. Its path stays
// /api/v1/search for the clients that use it.
func (s *Server) handleFindShows(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeError(w, http.StatusBadRequest, "missing search text: ?q=")
		return
	}
	found, err := s.catalog.FindShows(r.Context(), q)
	if err != nil {
		s.upstreamError(w, "search TVDB", err)
		return
	}
	writeJSON(w, http.StatusOK, found)
}

// handlePreview describes a show on TVDB before it is added, with the
// rules of the profile it would get.
func (s *Server) handlePreview(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("tvdb_id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "expected a TVDB series ID")
		return
	}
	p, err := s.catalog.Preview(r.Context(), id)
	switch {
	case errors.Is(err, catalog.ErrUnknownSeries):
		writeError(w, http.StatusNotFound, err.Error())
	case err != nil:
		s.upstreamError(w, "describe a TVDB series", err)
	default:
		original := selection.OriginalLanguage(p.Language)
		profile := s.defaultProfileFor(p.Type, original)
		p.Rules, p.LanguageNote = profile.Describe(), selection.OriginalNote(profile, original)
		writeJSON(w, http.StatusOK, p)
	}
}

// handleListSeries lists the shows with a summary of each: episode counts,
// size, next air date and the most urgent episode.
func (s *Server) handleListSeries(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.Library(r.Context(), s.now(), s.schedule())
	if err != nil {
		s.internalError(w, "list series", err)
		return
	}
	if list == nil {
		list = []store.Show{}
	}
	writeJSON(w, http.StatusOK, list)
}

// handleAddSeries adds a show and takes over its files in the library.
// monitor says which of its episodes the monitor gets; new ones when left
// out.
func (s *Server) handleAddSeries(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TVDBID  int64  `json:"tvdb_id"`
		Monitor string `json:"monitor"`
	}
	if err := readJSON(r, &req); err != nil || req.TVDBID <= 0 {
		writeError(w, http.StatusBadRequest, `expected {"tvdb_id": <number>, "monitor": "new", "all" or "off"}`)
		return
	}
	req.Monitor = cmp.Or(req.Monitor, store.MonitorNew)
	if !slices.Contains(store.MonitorModes, req.Monitor) {
		writeError(w, http.StatusBadRequest, `monitor must be "new", "all" or "off"`)
		return
	}
	// The show starts without the monitor, so it does not search episodes
	// whose files are in the library before garner took them over.
	err := s.catalog.Add(r.Context(), req.TVDBID, store.MonitorOff)
	switch {
	case errors.Is(err, catalog.ErrExists):
		writeError(w, http.StatusConflict, err.Error())
		return
	case errors.Is(err, catalog.ErrUnknownSeries):
		writeError(w, http.StatusNotFound, err.Error())
		return
	case err != nil:
		s.upstreamError(w, "add series", err)
		return
	}
	// The show is added: finish it even when the client stops waiting.
	ctx := context.WithoutCancel(r.Context())
	var taken *api.TakeOver
	if s.imports != nil {
		t, err := s.imports.TakeOver(ctx, req.TVDBID)
		if err != nil {
			s.log.Error("take over files", "series", req.TVDBID, "err", err)
			t.Notes = append(t.Notes, "garner could not finish looking for files: "+err.Error())
		}
		taken = &t
	}
	if req.Monitor != store.MonitorOff {
		if err := s.store.SetMonitor(ctx, req.TVDBID, req.Monitor, s.now()); err != nil {
			s.internalError(w, "set monitor", err)
			return
		}
		s.wakeMonitor()
	}
	if d, ok := s.seriesDetail(w, r.WithContext(ctx), req.TVDBID); ok {
		d.TakenOver = taken
		writeJSON(w, http.StatusCreated, d)
	}
}

func (s *Server) handleGetSeries(w http.ResponseWriter, r *http.Request) {
	id, ok := seriesID(w, r)
	if ok {
		s.writeSeries(w, r, id, http.StatusOK)
	}
}

func (s *Server) handleRefreshSeries(w http.ResponseWriter, r *http.Request) {
	id, ok := seriesID(w, r)
	if !ok {
		return
	}
	exists, err := s.store.HasSeries(r.Context(), id)
	if err != nil {
		s.internalError(w, "refresh series", err)
		return
	}
	if !exists {
		writeError(w, http.StatusNotFound, "series is not in the catalogue")
		return
	}
	err = s.catalog.Refresh(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "the show was deleted while it was refreshed")
		return
	}
	if err != nil {
		s.upstreamError(w, "refresh series", err)
		return
	}
	s.writeSeries(w, r, id, http.StatusOK)
}

func (s *Server) writeSeries(w http.ResponseWriter, r *http.Request, id int64, status int) {
	if d, ok := s.seriesDetail(w, r, id); ok {
		writeJSON(w, status, d)
	}
}

// seriesDetail gathers what clients show of a show; on failure it answers
// the request itself.
func (s *Server) seriesDetail(w http.ResponseWriter, r *http.Request, id int64) (api.SeriesDetail, bool) {
	d, err := s.store.LoadSeries(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "series is not in the catalogue")
		return api.SeriesDetail{}, false
	}
	if err != nil {
		s.internalError(w, "load series", err)
		return api.SeriesDetail{}, false
	}
	summary, states, err := s.store.ShowStatus(r.Context(), id, s.now(), s.schedule())
	if err != nil {
		s.internalError(w, "summarise series", err)
		return api.SeriesDetail{}, false
	}
	profile := s.profileFor(d.Series)
	original := selection.OriginalLanguage(d.Series.OriginalLanguage)
	detail := api.SeriesDetail{
		SeriesData: d, Issues: catalog.Issues(d), Summary: summary, States: states, Best: profile.Best(),
		Profile: profile.Name, Rules: profile.Describe(), Profiles: s.profileInfos(d.Series), LanguageName: catalog.LanguageName(d.Series.OriginalLanguage), LanguageNote: selection.OriginalNote(profile, original),
		URL: catalog.SeriesURL(d.Series.Slug, d.Series.ID), MonitorOff: s.monitorOff(), TypeFolders: s.typeFolders(),
	}
	if detail.IgnoredSeasons, err = s.store.IgnoredSeasons(r.Context(), id); err != nil {
		s.internalError(w, "load ignored seasons", err)
		return api.SeriesDetail{}, false
	}
	if folder, err := importer.ShowFolder(s.cfg.Library, d.Series); err == nil {
		detail.Folder = folder
	}
	if s.monitor != nil {
		if p, ok := s.monitor.ShowSearch(id); ok {
			detail.Searching = &p
		}
	}
	return detail, true
}

// handleSetMonitoring sets an explicit choice, so a retried request never
// toggles the setting back.
func (s *Server) handleSetMonitoring(w http.ResponseWriter, r *http.Request) {
	id, ok := seriesID(w, r)
	if !ok {
		return
	}
	var c api.MonitorChoice
	if err := readJSON(r, &c); err != nil || c.EpisodeID < 0 || c.Season < 0 || (c.EpisodeID == 0) == (c.Season == 0) ||
		c.Mode != api.MonitorIgnore && c.Mode != api.MonitorFollow {
		writeError(w, http.StatusBadRequest, "name either an episode or a regular season and choose ignore or follow")
		return
	}
	err := s.store.SetMonitoring(r.Context(), id, c, s.now())
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "the episode or season is not in this show")
	case errors.Is(err, store.ErrBusy):
		writeError(w, http.StatusConflict, "a download or import is running for this episode or season; try again when it finishes")
	case err != nil:
		s.internalError(w, "change episode monitoring", err)
	default:
		s.events.publish(Event{Type: api.EventSeriesUpdated, Data: api.SeriesChanged{ID: id}})
		s.wakeMonitor()
		s.writeSeries(w, r, id, http.StatusOK)
	}
}

// handleUpdateSeries changes any of a show's profile, type and monitor mode.
func (s *Server) handleUpdateSeries(w http.ResponseWriter, r *http.Request) {
	id, ok := seriesID(w, r)
	if !ok {
		return
	}
	var req struct {
		ProfileID int64  `json:"profile_id"`
		Type      string `json:"type"`
		Monitor   string `json:"monitor"`
	}
	err := readJSON(r, &req)
	switch {
	case err != nil || req.ProfileID == 0 && req.Type == "" && req.Monitor == "",
		req.ProfileID < 0,
		req.Type != "" && req.Type != store.TypeTV && req.Type != store.TypeAnime,
		req.Monitor != "" && !slices.Contains(store.MonitorModes, req.Monitor):
		writeError(w, http.StatusBadRequest, `expected any of {"profile_id": a profile's ID, "type": "tv" or "anime", "monitor": "new", "all" or "off"}`)
		return
	}
	// One transaction: a failure leaves the show as it was, so clients
	// showing it need no update.
	err = s.store.ChangeSeries(r.Context(), id, store.SeriesChange{ProfileID: req.ProfileID, Type: req.Type, Monitor: req.Monitor}, s.now())
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "series is not in the catalogue")
		return
	case errors.Is(err, store.ErrNoProfile):
		writeError(w, http.StatusBadRequest, "no profile has that ID")
		return
	case err != nil:
		s.internalError(w, "update series", err)
		return
	}
	s.events.publish(Event{Type: api.EventSeriesUpdated, Data: api.SeriesChanged{ID: id}})
	// Episodes may be due now: a new mode, or cleared searches.
	s.wakeMonitor()
	s.writeSeries(w, r, id, http.StatusOK)
}

// handleDeleteSeries removes a show and cancels its running downloads.
// files=delete also deletes the files garner imported for it; files=keep
// leaves them in the library. One of them is required, so a bare request
// never deletes files.
func (s *Server) handleDeleteSeries(w http.ResponseWriter, r *http.Request) {
	id, ok := seriesID(w, r)
	if !ok {
		return
	}
	var keep bool
	switch r.URL.Query().Get("files") {
	case "keep":
		keep = true
	case "delete":
	default:
		writeError(w, http.StatusBadRequest, "say what happens to the show's files: files=keep or files=delete")
		return
	}
	ctx := r.Context()
	del, err := importer.StartDeletion(ctx, s.store, s.imports, id, !keep)
	switch {
	case errors.Is(err, importer.ErrBusy), errors.Is(err, importer.ErrMoving):
		writeError(w, http.StatusConflict, err.Error())
		return
	case errors.Is(err, importer.ErrNoLibrary):
		writeError(w, http.StatusServiceUnavailable, "deleting a show's files needs library.tv or library.anime and ffprobe; delete it with files=keep to leave them in place")
		return
	case err != nil:
		s.internalError(w, "delete series", err)
		return
	}
	defer del.Abort()
	busy := del.Busy
	if len(busy) > 0 && s.downloads == nil {
		writeError(w, http.StatusConflict, "the show has running downloads, and SABnzbd is not configured to cancel them")
		return
	}
	for i, d := range busy {
		// One that ended meanwhile needs no cancelling.
		if _, err := s.downloads.Cancel(ctx, d, "cancelled: the show was deleted"); err != nil && !errors.Is(err, store.ErrNotRunning) {
			s.log.Error("cancel download", "download", d.ID, "err", err)
			msg := "could not cancel a download in SABnzbd, so the show stays: " + err.Error()
			if i > 0 {
				msg = fmt.Sprintf("cancelled %d of %d downloads, then SABnzbd failed, so the show stays; delete it again to finish: %v", i, len(busy), err)
			}
			writeError(w, http.StatusBadGateway, msg)
			return
		}
	}
	// Records first: if a download started meanwhile, nothing is touched.
	// Files left on disk are visible and can be removed by hand; records of
	// files that are gone would not be.
	err = s.store.DeleteSeries(ctx, id)
	cancelled := ""
	if len(busy) > 0 {
		cancelled = fmt.Sprintf(" Its %d running downloads were already cancelled.", len(busy))
	}
	if errors.Is(err, store.ErrBusy) {
		writeError(w, http.StatusConflict, "a download or import of this show started while deleting it; delete it again."+cancelled)
		return
	}
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "series is not in the catalogue")
		return
	}
	if err != nil {
		s.log.Error("delete series", "series", id, "err", err)
		writeError(w, http.StatusInternalServerError, "could not delete the show; it stays."+cancelled)
		return
	}
	if keep {
		s.log.Info("deleted a show, kept its files", "series", id, "files", del.Files)
		s.events.publish(Event{Type: api.EventSeriesDeleted, Data: api.SeriesChanged{ID: id}})
		writeJSON(w, http.StatusOK, api.Deleted{Kept: del.Files, Bytes: del.Bytes, Problems: []string{}})
		return
	}
	removed, problems := del.Finish(ctx)
	s.log.Info("deleted a show", "series", id, "files", len(removed))
	s.events.publish(Event{Type: api.EventSeriesDeleted, Data: api.SeriesChanged{ID: id}})
	if problems == nil {
		problems = []string{}
	}
	writeJSON(w, http.StatusOK, api.Deleted{Files: len(removed), Bytes: del.Bytes, Problems: problems})
}

func seriesID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid series ID")
		return 0, false
	}
	return id, true
}

// upstreamError reports a failure that likely comes from TVDB or TheXEM.
func (s *Server) upstreamError(w http.ResponseWriter, what string, err error) {
	s.log.Error(what, "err", err)
	writeError(w, http.StatusBadGateway, err.Error())
}

// typeFolders maps each show type to its library folder, for the types
// whose folder is set.
func (s *Server) typeFolders() map[string]string {
	out := map[string]string{}
	if s.cfg.Library.TV != "" {
		out[api.TypeTV] = s.cfg.Library.TV
	}
	if s.cfg.Library.Anime != "" {
		out[api.TypeAnime] = s.cfg.Library.Anime
	}
	return out
}
