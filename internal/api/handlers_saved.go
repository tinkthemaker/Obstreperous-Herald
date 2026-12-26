package api

import (
	"fmt"
	"net/http"

	"github.com/obra/edition/internal/model"
	"github.com/obra/edition/internal/service"
)

// saveURL stores a web URL in the read-it-later queue. New bookmarks answer
// 201; canonical duplicates refresh the existing article and answer 200.
func (h *handlers) saveURL(w http.ResponseWriter, r *http.Request) {
	if h.saved == nil {
		WriteError(w, http.StatusServiceUnavailable, "saved unavailable")
		return
	}
	var body service.SaveURLInput
	if !decodeJSONBody(w, r, &body) {
		return
	}
	result, err := h.saved.SaveURL(r.Context(), body)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	status := http.StatusOK
	if result.Created {
		status = http.StatusCreated
	}
	WriteJSON(w, status, struct {
		Article      model.Article `json:"article"`
		Created      bool          `json:"created"`
		Deduplicated bool          `json:"deduplicated"`
	}{Article: result.Article, Created: result.Created, Deduplicated: result.Deduplicated})
}

// updateSaved edits a bookmark's title and/or note.
func (h *handlers) updateSaved(w http.ResponseWriter, r *http.Request) {
	if h.saved == nil {
		WriteError(w, http.StatusServiceUnavailable, "saved unavailable")
		return
	}
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var body struct {
		Title *string `json:"title"`
		Note  *string `json:"note"`
	}
	if !decodeJSONBody(w, r, &body) {
		return
	}
	article, err := h.saved.UpdateSaved(r.Context(), id, body.Title, body.Note)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, struct {
		Article model.Article `json:"article"`
	}{Article: article})
}

// refetchSaved re-downloads and re-extracts a bookmark's readable content.
func (h *handlers) refetchSaved(w http.ResponseWriter, r *http.Request) {
	if h.saved == nil {
		WriteError(w, http.StatusServiceUnavailable, "saved unavailable")
		return
	}
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	article, err := h.saved.RefetchSaved(r.Context(), id)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, struct {
		Article model.Article `json:"article"`
	}{Article: article})
}

// deleteSaved removes a bookmark from the saved queue.
func (h *handlers) deleteSaved(w http.ResponseWriter, r *http.Request) {
	if h.saved == nil {
		WriteError(w, http.StatusServiceUnavailable, "saved unavailable")
		return
	}
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := h.saved.DeleteSaved(r.Context(), id); err != nil {
		writeServiceError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// savedMarkdown exports one saved article as Markdown with YAML frontmatter.
func (h *handlers) savedMarkdown(w http.ResponseWriter, r *http.Request) {
	if h.saved == nil {
		WriteError(w, http.StatusServiceUnavailable, "saved unavailable")
		return
	}
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	filename, md, err := h.saved.ExportMarkdown(r.Context(), id)
	if err != nil {
		writeServiceError(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(md))
}
