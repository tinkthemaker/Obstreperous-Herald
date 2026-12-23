package api

import (
	"net/http"

	"github.com/obra/edition/internal/service"
)

// getAISettings returns the reader's choices about AI features.
func (h *handlers) getAISettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if h.aiSettings == nil {
		WriteError(w, http.StatusServiceUnavailable, "AI settings unavailable")
		return
	}
	settings, err := h.aiSettings.GetAISettings(r.Context())
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, settings)
}

// updateAISettings stores the settings present in the request body.
func (h *handlers) updateAISettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if h.aiSettings == nil {
		WriteError(w, http.StatusServiceUnavailable, "AI settings unavailable")
		return
	}
	var patch service.AISettingsPatch
	if !decodeJSONBody(w, r, &patch) {
		return
	}
	settings, err := h.aiSettings.UpdateAISettings(r.Context(), patch)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, settings)
}
