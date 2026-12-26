package api

import (
	"net/http"
	"strconv"
)

// aiUsageStats returns rolled-up daily AI usage, errors, tokens, and latency.
func (h *handlers) aiUsageStats(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if h.aiUsage == nil {
		WriteError(w, http.StatusNotImplemented, "ai usage stats unavailable")
		return
	}
	days := 0
	if raw := r.URL.Query().Get("days"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			WriteError(w, http.StatusBadRequest, "invalid days")
			return
		}
		days = parsed
	}
	summary, err := h.aiUsage.Summary(r.Context(), days, h.aiDailyTokenBudget)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, summary)
}
