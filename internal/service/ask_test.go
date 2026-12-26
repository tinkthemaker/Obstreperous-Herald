package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/model"
)

type stubAskLLM struct {
	replyJSON string
}

func (s *stubAskLLM) GenerateJSON(_ context.Context, _, _, _ string, out any) error {
	return json.Unmarshal([]byte(s.replyJSON), out)
}

func TestAskServiceVerifiesQuotesAndDropsHallucinations(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)

	var feedID, artID int64
	_ = d.WriteQueryRow(ctx, `INSERT INTO feeds (kind, url, title) VALUES ('rss', 'https://example.com/rss', 'Tech News') RETURNING id`).Scan(&feedID)
	now := db.FormatTime(time.Now().UTC())
	_ = d.WriteQueryRow(ctx, `
		INSERT INTO articles (feed_id, guid, url, title, content_text, published_at)
		VALUES (?, '1', 'https://example.com/chips', 'Chip Export Controls', 'Congress passed bipartisan chip export restrictions targeting advanced AI accelerators.', ?)
		RETURNING id`, feedID, now).Scan(&artID)

	searchSvc := NewSearchService(d, nil, "", NewStreamService(d))
	if _, err := NewAskService(d, searchSvc, nil, "").Ask(ctx, model.AskRequest{Question: "chips"}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("expected ErrUnavailable without LLM, got %v", err)
	}

	reply, _ := json.Marshal(map[string]any{
		"summary": "Congress passed chip export rules and the ban starts Friday.",
		"claims": []map[string]any{
			{
				"text":     "Congress passed bipartisan export controls on AI accelerators.",
				"evidence": []map[string]any{{"article_id": artID, "quote": "Congress passed bipartisan chip export restrictions"}},
			},
			{
				"text":     "Hallucinated claim should be dropped.",
				"evidence": []map[string]any{{"article_id": artID, "quote": "this quote does not exist anywhere in article"}},
			},
		},
	})
	svc := NewAskService(d, searchSvc, &stubAskLLM{replyJSON: string(reply)}, "mistral-5-flash")
	resp, err := svc.Ask(ctx, model.AskRequest{Question: "chip export"})
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if resp.Unverified {
		t.Fatal("expected verified response")
	}
	if strings.Contains(resp.Summary, "Friday") || !strings.Contains(resp.Summary, "Congress passed bipartisan export controls on AI accelerators.") {
		t.Fatalf("expected summary rebuilt from verified claims without dropped claim text, got %q", resp.Summary)
	}
	if len(resp.Claims) != 1 || resp.Claims[0].Text != "Congress passed bipartisan export controls on AI accelerators." {
		t.Fatalf("unexpected verified claims: %+v", resp.Claims)
	}
	if len(resp.Sources) != 1 || resp.Sources[0].ArticleID != artID {
		t.Fatalf("unexpected sources: %+v", resp.Sources)
	}

	// All claims verified -> preserve model summary verbatim.
	allGoodReply, _ := json.Marshal(map[string]any{
		"summary": "Custom verified summary.",
		"claims": []map[string]any{
			{
				"text":     "Congress passed bipartisan export controls on AI accelerators.",
				"evidence": []map[string]any{{"article_id": artID, "quote": "Congress passed bipartisan chip export restrictions"}},
			},
		},
	})
	allGoodResp, err := NewAskService(d, searchSvc, &stubAskLLM{replyJSON: string(allGoodReply)}, "mistral-5-flash").
		Ask(ctx, model.AskRequest{Question: "chip export"})
	if err != nil {
		t.Fatalf("Ask all verified: %v", err)
	}
	if allGoodResp.Summary != "Custom verified summary." {
		t.Fatalf("expected original summary preserved when no claims dropped, got %q", allGoodResp.Summary)
	}

	// All fabricated quotes -> Unverified with empty summary.
	badReply, _ := json.Marshal(map[string]any{
		"summary": "Should be cleared",
		"claims": []map[string]any{
			{
				"text":     "Fake claim",
				"evidence": []map[string]any{{"article_id": artID, "quote": "completely invented quote text here"}},
			},
		},
	})
	badResp, err := NewAskService(d, searchSvc, &stubAskLLM{replyJSON: string(badReply)}, "mistral-5-flash").
		Ask(ctx, model.AskRequest{Question: "chip export"})
	if err != nil {
		t.Fatalf("Ask unverified: %v", err)
	}
	if !badResp.Unverified || badResp.Summary != "" || len(badResp.Claims) != 0 {
		t.Fatalf("expected unverified empty summary, got %+v", badResp)
	}
}
