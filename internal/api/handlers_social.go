package api

import (
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/obra/edition/internal/model"
	"github.com/obra/edition/internal/service"
	"github.com/obra/edition/internal/social"
)

var reRedactFeedbackPath = regexp.MustCompile(`(/feeds/)[^/?#\s"]+`)

func (h *handlers) requireSocial(w http.ResponseWriter) bool {
	if h.social == nil {
		WriteError(w, http.StatusServiceUnavailable, "social unavailable")
		return false
	}
	return true
}

// listSocialSources returns connected social sources and muted social accounts.
func (h *handlers) listSocialSources(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.requireSocial(w) {
		return
	}
	sources, muted, err := h.social.ListSources(r.Context())
	if err != nil {
		writeServiceError(w, err)
		return
	}
	if sources == nil {
		sources = []model.SocialSource{}
	}
	if muted == nil {
		muted = []model.SocialAccount{}
	}
	WriteJSON(w, http.StatusOK, struct {
		Sources       []model.SocialSource  `json:"sources"`
		MutedAccounts []model.SocialAccount `json:"muted_accounts"`
	}{Sources: sources, MutedAccounts: muted})
}

// connectBluesky authenticates and connects a Bluesky account via app password.
func (h *handlers) connectBluesky(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.requireSocial(w) {
		return
	}
	var body service.ConnectBlueskyInput
	if !decodeJSONBody(w, r, &body) {
		return
	}
	source, err := h.social.ConnectBluesky(r.Context(), body)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusCreated, struct {
		Source model.SocialSource `json:"source"`
	}{Source: source})
}

// connectJSONFeed validates and connects a JSON Feed 1.1 or Feedback social feed source.
func (h *handlers) connectJSONFeed(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.requireSocial(w) {
		return
	}
	var body service.ConnectJSONFeedInput
	if !decodeJSONBody(w, r, &body) {
		return
	}
	source, err := h.social.ConnectJSONFeed(r.Context(), body)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusCreated, struct {
		Source model.SocialSource `json:"source"`
	}{Source: source})
}

// connectFeedback validates and connects a Feedback instance via base URL or tokenized URL.
func (h *handlers) connectFeedback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.requireSocial(w) {
		return
	}
	var body service.ConnectFeedbackInput
	if !decodeJSONBody(w, r, &body) {
		return
	}
	source, err := h.social.ConnectFeedback(r.Context(), body)
	if err != nil {
		if errors.Is(err, service.ErrInvalidInput) {
			detail := strings.TrimSpace(strings.TrimPrefix(err.Error(), service.ErrInvalidInput.Error()+": "))
			detail = social.RedactFeedURL(detail)
			detail = reRedactFeedbackPath.ReplaceAllString(detail, "${1}***")
			if tok := strings.TrimSpace(body.Token); len(tok) >= 4 {
				detail = strings.ReplaceAll(detail, tok, "***")
				if escaped := url.PathEscape(tok); len(escaped) >= 4 && escaped != tok {
					detail = strings.ReplaceAll(detail, escaped, "***")
				}
			}
			if detail == "" {
				detail = service.ErrInvalidInput.Error()
			}
			WriteError(w, http.StatusBadRequest, detail)
			return
		}
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusCreated, struct {
		Source model.SocialSource `json:"source"`
	}{Source: source})
}

// connectDiscussions enables a public Hacker News or Lobsters backlink source.
func (h *handlers) connectDiscussions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.requireSocial(w) {
		return
	}
	var body struct {
		Platform string `json:"platform"`
	}
	if !decodeJSONBody(w, r, &body) {
		return
	}
	source, err := h.social.ConnectDiscussions(r.Context(), body.Platform)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusCreated, struct {
		Source model.SocialSource `json:"source"`
	}{Source: source})
}

// updateSocialSource updates enabled state and display/polling preferences for a source.
func (h *handlers) updateSocialSource(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.requireSocial(w) {
		return
	}
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var body service.SocialSourcePatch
	if !decodeJSONBody(w, r, &body) {
		return
	}
	source, err := h.social.UpdateSource(r.Context(), id, body)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, struct {
		Source model.SocialSource `json:"source"`
	}{Source: source})
}

// disconnectSocialSource removes a connected social source while preserving imported articles.
func (h *handlers) disconnectSocialSource(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.requireSocial(w) {
		return
	}
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := h.social.DisconnectSource(r.Context(), id); err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, struct {
		Status string `json:"status"`
	}{Status: "ok"})
}

// syncSocialSource queues follow-graph and timeline sync jobs for a source.
func (h *handlers) syncSocialSource(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.requireSocial(w) {
		return
	}
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := h.social.TriggerSync(r.Context(), id); err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusAccepted, struct {
		Status string `json:"status"`
	}{Status: "queued"})
}

// muteSocialAccount toggles mute state on a social author inside Edition.
func (h *handlers) muteSocialAccount(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.requireSocial(w) {
		return
	}
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var body struct {
		Muted *bool `json:"muted"`
	}
	if !decodeJSONBody(w, r, &body) {
		return
	}
	if body.Muted == nil {
		WriteError(w, http.StatusBadRequest, "muted is required")
		return
	}
	account, err := h.social.SetAccountMuted(r.Context(), id, *body.Muted)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, struct {
		Account model.SocialAccount `json:"account"`
	}{Account: account})
}

// storyVoices returns the full ranked social voices summary for a cluster or article.
func (h *handlers) storyVoices(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.requireSocial(w) {
		return
	}
	kind := r.PathValue("kind")
	if kind != "cluster" && kind != "article" {
		WriteError(w, http.StatusBadRequest, "invalid story kind")
		return
	}
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	summary, err := h.social.GetVoices(r.Context(), kind, id, coverageRefresh(r))
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, summary)
}

// ingestSocialPosts accepts provider-agnostic social posts from external push collectors.
func (h *handlers) ingestSocialPosts(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !h.requireSocial(w) {
		return
	}
	var body struct {
		Posts []model.SocialIngestPost `json:"posts"`
	}
	if !decodeJSONBody(w, r, &body) {
		return
	}
	if body.Posts == nil {
		WriteError(w, http.StatusBadRequest, "posts is required")
		return
	}
	if len(body.Posts) > 100 {
		WriteError(w, http.StatusBadRequest, "too many posts")
		return
	}
	result, err := h.social.IngestExternalPosts(r.Context(), body.Posts)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, result)
}
