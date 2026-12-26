package api

import "net/http"

// listEditions returns the most recent dated edition headers.
func (h *handlers) listEditions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if h.editions == nil {
		WriteError(w, http.StatusNotImplemented, "editions unavailable")
		return
	}
	editions, err := h.editions.ListEditionsByCadence(r.Context(), r.URL.Query().Get("cadence"), 0)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, editions)
}

// latestEdition returns the uniform latest-edition envelope. It answers 200
// even before the first edition exists so the Front Page can show its
// "building" state.
func (h *handlers) latestEdition(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if h.editions == nil {
		WriteError(w, http.StatusNotImplemented, "editions unavailable")
		return
	}
	latest, err := h.editions.GetLatestByCadence(r.Context(), r.URL.Query().Get("cadence"))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, latest)
}

// editionByID returns one dated edition with its topic briefs.
func (h *handlers) editionByID(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if h.editions == nil {
		WriteError(w, http.StatusNotImplemented, "editions unavailable")
		return
	}
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	edition, err := h.editions.GetEdition(r.Context(), id)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, edition)
}

// refreshEdition queues a new edition unless one is already generating.
func (h *handlers) refreshEdition(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if h.editions == nil {
		WriteError(w, http.StatusNotImplemented, "editions unavailable")
		return
	}
	status, err := h.editions.RequestRefreshByCadence(r.Context(), r.URL.Query().Get("cadence"))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusAccepted, map[string]string{"status": status})
}
