package api

import (
	"net/http"

	"github.com/obra/edition/internal/model"
	"github.com/obra/edition/internal/service"
)

func (h *handlers) listRules(w http.ResponseWriter, r *http.Request) {
	if h.rules == nil {
		WriteError(w, http.StatusNotImplemented, "rules unavailable")
		return
	}
	items, err := h.rules.List(r.Context())
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, items)
}

func (h *handlers) createRule(w http.ResponseWriter, r *http.Request) {
	if h.rules == nil {
		WriteError(w, http.StatusNotImplemented, "rules unavailable")
		return
	}
	var body struct {
		Name          string `json:"name"`
		FeedID        *int64 `json:"feed_id"`
		Priority      int    `json:"priority"`
		Enabled       *bool  `json:"enabled"`
		TitleRegex    string `json:"title_regex"`
		URLRegex      string `json:"url_regex"`
		AuthorRegex   string `json:"author_regex"`
		MinWords      int    `json:"min_words"`
		MaxWords      int    `json:"max_words"`
		Action        string `json:"action"`
		ActionTopicID *int64 `json:"action_topic_id"`
	}
	if !decodeJSONBody(w, r, &body) {
		return
	}
	enabled := true
	if body.Enabled != nil {
		enabled = *body.Enabled
	}
	created, err := h.rules.Create(r.Context(), model.FeedRule{
		Name:          body.Name,
		FeedID:        body.FeedID,
		Priority:      body.Priority,
		Enabled:       enabled,
		TitleRegex:    body.TitleRegex,
		URLRegex:      body.URLRegex,
		AuthorRegex:   body.AuthorRegex,
		MinWords:      body.MinWords,
		MaxWords:      body.MaxWords,
		Action:        body.Action,
		ActionTopicID: body.ActionTopicID,
	})
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusCreated, created)
}

func (h *handlers) updateRule(w http.ResponseWriter, r *http.Request) {
	if h.rules == nil {
		WriteError(w, http.StatusNotImplemented, "rules unavailable")
		return
	}
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var body struct {
		Name          *string `json:"name"`
		FeedID        *int64  `json:"feed_id"`
		ClearFeedID   bool    `json:"clear_feed_id"`
		Priority      *int    `json:"priority"`
		Enabled       *bool   `json:"enabled"`
		TitleRegex    *string `json:"title_regex"`
		URLRegex      *string `json:"url_regex"`
		AuthorRegex   *string `json:"author_regex"`
		MinWords      *int    `json:"min_words"`
		MaxWords      *int    `json:"max_words"`
		Action        *string `json:"action"`
		ActionTopicID *int64  `json:"action_topic_id"`
	}
	if !decodeJSONBody(w, r, &body) {
		return
	}
	updated, err := h.rules.Update(r.Context(), id, service.RuleUpdate{
		Name:          body.Name,
		FeedID:        body.FeedID,
		ClearFeedID:   body.ClearFeedID,
		Priority:      body.Priority,
		Enabled:       body.Enabled,
		TitleRegex:    body.TitleRegex,
		URLRegex:      body.URLRegex,
		AuthorRegex:   body.AuthorRegex,
		MinWords:      body.MinWords,
		MaxWords:      body.MaxWords,
		Action:        body.Action,
		ActionTopicID: body.ActionTopicID,
	})
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, updated)
}

func (h *handlers) deleteRule(w http.ResponseWriter, r *http.Request) {
	if h.rules == nil {
		WriteError(w, http.StatusNotImplemented, "rules unavailable")
		return
	}
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := h.rules.Delete(r.Context(), id); err != nil {
		writeServiceError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handlers) previewRule(w http.ResponseWriter, r *http.Request) {
	if h.rules == nil {
		WriteError(w, http.StatusNotImplemented, "rules unavailable")
		return
	}
	var body struct {
		FeedID      *int64 `json:"feed_id"`
		TitleRegex  string `json:"title_regex"`
		URLRegex    string `json:"url_regex"`
		AuthorRegex string `json:"author_regex"`
		MinWords    int    `json:"min_words"`
		MaxWords    int    `json:"max_words"`
		Action      string `json:"action"`
		Limit       int    `json:"limit"`
	}
	if !decodeJSONBody(w, r, &body) {
		return
	}
	resp, err := h.rules.Preview(r.Context(), model.FeedRule{
		FeedID:      body.FeedID,
		TitleRegex:  body.TitleRegex,
		URLRegex:    body.URLRegex,
		AuthorRegex: body.AuthorRegex,
		MinWords:    body.MinWords,
		MaxWords:    body.MaxWords,
		Action:      body.Action,
	}, body.Limit)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, resp)
}
