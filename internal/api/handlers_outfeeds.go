package api

import (
	"net/http"
	"strconv"
	"strings"
)

func (h *handlers) outFeedEditions(w http.ResponseWriter, r *http.Request) {
	if h.outFeeds == nil {
		WriteError(w, http.StatusNotImplemented, "outfeeds unavailable")
		return
	}
	limit := parseOptionalLimit(r)
	body, err := h.outFeeds.EditionsAtom(r.Context(), r.URL.Query().Get("cadence"), limit)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeAtomXML(w, body)
}

func (h *handlers) outFeedSaved(w http.ResponseWriter, r *http.Request) {
	if h.outFeeds == nil {
		WriteError(w, http.StatusNotImplemented, "outfeeds unavailable")
		return
	}
	body, err := h.outFeeds.SavedAtom(r.Context(), parseOptionalLimit(r))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeAtomXML(w, body)
}

func (h *handlers) outFeedTopic(w http.ResponseWriter, r *http.Request) {
	if h.outFeeds == nil {
		WriteError(w, http.StatusNotImplemented, "outfeeds unavailable")
		return
	}
	slug := strings.TrimSuffix(r.PathValue("slug"), ".xml")
	body, err := h.outFeeds.TopicAtom(r.Context(), slug, parseOptionalLimit(r))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	writeAtomXML(w, body)
}

func parseOptionalLimit(r *http.Request) int {
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

func writeAtomXML(w http.ResponseWriter, body []byte) {
	w.Header().Set("Content-Type", "application/atom+xml; charset=utf-8")
	w.Header().Set("Cache-Control", "private, max-age=300")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}
