package api

import (
	"net/http"
	"strconv"

	"github.com/obra/edition/internal/model"
)

// search runs an archive search over FTS5, semantic vectors, or hybrid RRF.
func (h *handlers) search(w http.ResponseWriter, r *http.Request) {
	if h.searchService == nil {
		WriteError(w, http.StatusServiceUnavailable, "search unavailable")
		return
	}
	values := r.URL.Query()
	query := model.SearchQuery{
		Query:  values.Get("q"),
		Mode:   values.Get("mode"),
		Scope:  values.Get("scope"),
		Filter: values.Get("filter"),
	}
	if raw := values.Get("id"); raw != "" {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			WriteError(w, http.StatusBadRequest, "invalid id")
			return
		}
		query.ScopeID = id
	}
	if raw := values.Get("limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil {
			WriteError(w, http.StatusBadRequest, "invalid limit")
			return
		}
		query.Limit = limit
	}

	response, err := h.searchService.Search(r.Context(), query)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, response)
}

// askArchive answers a natural-language question over the archive using hybrid
// search and quote-verified LLM claims.
func (h *handlers) askArchive(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if h.ask == nil {
		WriteError(w, http.StatusServiceUnavailable, "ask archive unavailable")
		return
	}
	var req model.AskRequest
	if !decodeJSONBody(w, r, &req) {
		return
	}
	resp, err := h.ask.Ask(r.Context(), req)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, resp)
}
