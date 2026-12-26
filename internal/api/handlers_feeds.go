package api

import (
	"bytes"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/obra/edition/internal/model"
	"github.com/obra/edition/internal/service"
)

// listFeeds returns every subscribed feed.
func (h *handlers) listFeeds(w http.ResponseWriter, r *http.Request) {
	feeds, err := h.feeds.ListFeeds(r.Context())
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, feeds)
}

// feedsHealth returns diagnostic health status for every subscribed feed.
func (h *handlers) feedsHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	staleDays := 0
	if raw := r.URL.Query().Get("stale_days"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			WriteError(w, http.StatusBadRequest, "invalid stale_days")
			return
		}
		staleDays = parsed
	}
	report, err := h.feeds.GetFeedsHealth(r.Context(), staleDays)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, report)
}

// discoverFeeds asks the configured discoverer which feeds a site serves.
func (h *handlers) discoverFeeds(w http.ResponseWriter, r *http.Request) {
	var body struct {
		URL string `json:"url"`
	}
	if !decodeJSONBody(w, r, &body) {
		return
	}

	feeds, err := h.feeds.DiscoverFeeds(r.Context(), body.URL)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, feeds)
}

// createFeed subscribes to a feed URL.
func (h *handlers) createFeed(w http.ResponseWriter, r *http.Request) {
	var body struct {
		URL        string `json:"url"`
		Title      string `json:"title"`
		CategoryID *int64 `json:"category_id"`
	}
	if !decodeJSONBody(w, r, &body) {
		return
	}

	feed, err := h.feeds.CreateFeed(r.Context(), body.URL, body.Title, body.CategoryID)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusCreated, feed)
}

// updateFeed applies the supplied feed fields; absent fields stay unchanged.
func (h *handlers) updateFeed(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var body struct {
		Title         *string `json:"title"`
		URL           *string `json:"url"`
		CategoryID    *int64  `json:"category_id"`
		CategoryName  *string `json:"category_name"`
		ClearCategory bool    `json:"clear_category"`
		Paused        *bool   `json:"paused"`
	}
	if !decodeJSONBody(w, r, &body) {
		return
	}

	feed, err := h.feeds.UpdateFeed(r.Context(), id, service.FeedUpdate{
		Title:         body.Title,
		URL:           body.URL,
		CategoryID:    body.CategoryID,
		CategoryName:  body.CategoryName,
		ClearCategory: body.ClearCategory,
		Paused:        body.Paused,
	})
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, feed)
}

// deleteFeed soft-unsubscribes a feed while preserving its historical articles.
func (h *handlers) deleteFeed(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := h.feeds.DeleteFeed(r.Context(), id); err != nil {
		writeServiceError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// importOPML accepts either a multipart upload in the "file" part or a raw
// OPML XML body.
func (h *handlers) importOPML(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, model.MaxOPMLBytes)

	var source io.Reader = r.Body
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "multipart/form-data") {
		file, _, err := r.FormFile("file")
		if err != nil {
			WriteError(w, http.StatusBadRequest, "missing OPML file")
			return
		}
		defer file.Close()
		source = file
	}

	imported, err := h.feeds.ImportOPML(r.Context(), source)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, struct {
		Imported int `json:"imported"`
	}{Imported: imported})
}

// exportOPML streams the OPML 2.0 export. The document is buffered first so
// an export failure yields a clean JSON 500 instead of partial XML.
func (h *handlers) exportOPML(w http.ResponseWriter, r *http.Request) {
	var buffer bytes.Buffer
	if err := h.feeds.ExportOPML(r.Context(), &buffer); err != nil {
		writeServiceError(w, err)
		return
	}

	w.Header().Set("Content-Type", "application/xml")
	w.Header().Set("Content-Disposition", `attachment; filename="edition-feeds.opml"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buffer.Bytes())
}
