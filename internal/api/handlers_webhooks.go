package api

import (
	"net/http"

	"github.com/obra/edition/internal/service"
)

func (h *handlers) listWebhooks(w http.ResponseWriter, r *http.Request) {
	if h.webhooks == nil {
		WriteError(w, http.StatusNotImplemented, "webhooks unavailable")
		return
	}
	items, err := h.webhooks.List(r.Context())
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, items)
}

func (h *handlers) createWebhook(w http.ResponseWriter, r *http.Request) {
	if h.webhooks == nil {
		WriteError(w, http.StatusNotImplemented, "webhooks unavailable")
		return
	}
	var input service.WebhookCreateInput
	if !decodeJSONBody(w, r, &input) {
		return
	}
	created, err := h.webhooks.Create(r.Context(), input)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusCreated, created)
}

func (h *handlers) updateWebhook(w http.ResponseWriter, r *http.Request) {
	if h.webhooks == nil {
		WriteError(w, http.StatusNotImplemented, "webhooks unavailable")
		return
	}
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var body struct {
		Name                  *string  `json:"name"`
		URL                   *string  `json:"url"`
		Secret                *string  `json:"secret"`
		ClearSecret           bool     `json:"clear_secret"`
		Events                []string `json:"events"`
		TopicID               *int64   `json:"topic_id"`
		ClearTopicID          bool     `json:"clear_topic_id"`
		MinIndependentSources *int     `json:"min_independent_sources"`
		Enabled               *bool    `json:"enabled"`
	}
	if !decodeJSONBody(w, r, &body) {
		return
	}
	updated, err := h.webhooks.Update(r.Context(), id, service.WebhookUpdate{
		Name:                  body.Name,
		URL:                   body.URL,
		Secret:                body.Secret,
		ClearSecret:           body.ClearSecret,
		Events:                body.Events,
		TopicID:               body.TopicID,
		ClearTopicID:          body.ClearTopicID,
		MinIndependentSources: body.MinIndependentSources,
		Enabled:               body.Enabled,
	})
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, updated)
}

func (h *handlers) deleteWebhook(w http.ResponseWriter, r *http.Request) {
	if h.webhooks == nil {
		WriteError(w, http.StatusNotImplemented, "webhooks unavailable")
		return
	}
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := h.webhooks.Delete(r.Context(), id); err != nil {
		writeServiceError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handlers) testWebhook(w http.ResponseWriter, r *http.Request) {
	if h.webhooks == nil {
		WriteError(w, http.StatusNotImplemented, "webhooks unavailable")
		return
	}
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	deliveryID, err := h.webhooks.SendTest(r.Context(), id)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusAccepted, map[string]string{"delivery_id": deliveryID})
}
