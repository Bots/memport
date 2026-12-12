// Wiki and review handlers: browsing the markdown wiki tier and
// working the auto-filed review queue. Same rule as the rest of the
// package -- thin wrappers over PortableMemory/wiki.Store, no logic
// of their own beyond JSON shaping.
package webapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/Bots/memport/internal/wiki"
)

type wikiPageSummary struct {
	Category   string   `json:"category"`
	Slug       string   `json:"slug"`
	Title      string   `json:"title"`
	Confidence string   `json:"confidence,omitempty"`
	Tags       []string `json:"tags,omitempty"`
	Updated    string   `json:"updated,omitempty"`
	Excerpt    string   `json:"excerpt,omitempty"`
}

func excerpt(body string, n int) string {
	body = strings.TrimSpace(body)
	// drop a leading "# Title" line, it's redundant with Fields["title"]
	if idx := strings.Index(body, "\n"); idx != -1 && strings.HasPrefix(body, "#") {
		body = strings.TrimSpace(body[idx+1:])
	}
	if len(body) <= n {
		return body
	}
	return body[:n] + "..."
}

func (h *Handler) WikiPages(w http.ResponseWriter, r *http.Request) {
	refs, err := h.Mem.Wiki.ListPages()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	summaries := make([]wikiPageSummary, 0, len(refs))
	for _, ref := range refs {
		fm, found, err := h.Mem.Wiki.ReadFrontmatter(ref.Category, ref.Slug)
		if err != nil || !found {
			continue
		}
		summaries = append(summaries, wikiPageSummary{
			Category:   ref.Category,
			Slug:       ref.Slug,
			Title:      fm.Fields["title"],
			Confidence: fm.Fields["confidence"],
			Tags:       fm.Tags,
			Updated:    fm.Fields["updated"],
			Excerpt:    excerpt(fm.Body, 200),
		})
	}
	writeJSON(w, http.StatusOK, summaries)
}

type wikiPageDetail struct {
	Category   string            `json:"category"`
	Slug       string            `json:"slug"`
	Title      string            `json:"title"`
	Confidence string            `json:"confidence,omitempty"`
	Tags       []string          `json:"tags,omitempty"`
	Fields     map[string]string `json:"fields"`
	Body       string            `json:"body"`
}

func (h *Handler) WikiPageDetail(w http.ResponseWriter, r *http.Request) {
	category, slug := r.PathValue("category"), r.PathValue("slug")
	fm, found, err := h.Mem.Wiki.ReadFrontmatter(category, slug)
	if errors.Is(err, wiki.ErrBadPath) {
		found, err = false, nil // same answer as a missing page: probing learns nothing
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if !found {
		writeErr(w, http.StatusNotFound, errors.New("no such page"))
		return
	}
	writeJSON(w, http.StatusOK, wikiPageDetail{
		Category:   category,
		Slug:       slug,
		Title:      fm.Fields["title"],
		Confidence: fm.Fields["confidence"],
		Tags:       fm.Tags,
		Fields:     fm.Fields,
		Body:       fm.Body,
	})
}

func (h *Handler) WikiReview(w http.ResponseWriter, r *http.Request) {
	pending, err := h.Mem.Review()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if pending == nil {
		pending = []wiki.UnreviewedPage{}
	}
	writeJSON(w, http.StatusOK, pending)
}

type wikiConfirmRequest struct {
	Category string `json:"category"`
	Slug     string `json:"slug"`
}

func (h *Handler) WikiConfirm(w http.ResponseWriter, r *http.Request) {
	var req wikiConfirmRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if req.Category == "" || req.Slug == "" {
		writeErr(w, http.StatusBadRequest, errors.New("category and slug are both required"))
		return
	}
	if err := h.Mem.Confirm(req.Category, req.Slug); err != nil {
		if errors.Is(err, wiki.ErrBadPath) {
			writeErr(w, http.StatusNotFound, errors.New("no such page"))
			return
		}
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"confirmed": true})
}
