package api

import (
	"net/http"
	"strings"
)

// clusterPreviousCoverage returns earlier coverage for a story cluster.
func (h *handlers) clusterPreviousCoverage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if h.coverage == nil {
		WriteError(w, http.StatusNotImplemented, "coverage unavailable")
		return
	}
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	coverage, err := h.coverage.GetClusterPreviousCoverage(r.Context(), id, coverageRefresh(r))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, coverage)
}

// articlePreviousCoverage returns earlier coverage for a standalone article.
func (h *handlers) articlePreviousCoverage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if h.coverage == nil {
		WriteError(w, http.StatusNotImplemented, "coverage unavailable")
		return
	}
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	coverage, err := h.coverage.GetArticlePreviousCoverage(r.Context(), id, coverageRefresh(r))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, coverage)
}

// clusterComparison returns how a story cluster's sources relate. It never
// calls an AI model.
func (h *handlers) clusterComparison(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if h.comparisons == nil {
		WriteError(w, http.StatusNotImplemented, "comparison unavailable")
		return
	}
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	comparison, err := h.comparisons.GetClusterComparison(r.Context(), id)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, comparison)
}

// coverageRefresh reads the interactive cache-bypass flag.
func coverageRefresh(r *http.Request) bool {
	switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get("refresh"))) {
	case "1", "true":
		return true
	default:
		return false
	}
}
