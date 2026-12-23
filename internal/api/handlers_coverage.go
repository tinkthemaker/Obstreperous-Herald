package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/obra/edition/internal/service"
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

// generateClusterComparison compares a story cluster's sources with the AI
// models and returns the stored result.
func (h *handlers) generateClusterComparison(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if h.comparisons == nil {
		WriteError(w, http.StatusNotImplemented, "comparison unavailable")
		return
	}
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	comparison, err := h.comparisons.GenerateClusterComparison(r.Context(), id)
	switch {
	case err == nil:
		WriteJSON(w, http.StatusOK, comparison)
	case r.Context().Err() != nil:
		// The reader left. The comparison carries on and is stored.
	case errors.Is(err, service.ErrUnavailable):
		WriteError(w, http.StatusServiceUnavailable, "AI is not set up on this server.")
	case errors.Is(err, service.ErrComparisonContext):
		WriteError(w, http.StatusUnprocessableEntity,
			"This model's context window is too small to compare these sources. Lower the comparison text limit in Settings.")
	case errors.Is(err, context.DeadlineExceeded):
		WriteError(w, http.StatusGatewayTimeout, "The comparison took too long and was stopped. Try again later.")
	case errors.Is(err, service.ErrComparisonUnverified):
		WriteError(w, http.StatusBadGateway,
			"Edition could not confirm anything the AI model returned, so there is nothing new to show. Try again, or use a different model if this keeps happening.")
	case errors.Is(err, service.ErrComparisonFailed):
		WriteError(w, http.StatusBadGateway, "The AI provider did not return a usable comparison. Try again later.")
	default:
		writeServiceError(w, err)
	}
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
