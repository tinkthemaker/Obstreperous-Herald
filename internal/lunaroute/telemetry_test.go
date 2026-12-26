package lunaroute

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/obra/edition/internal/model"
)

func TestClientUsageHookAndBudgetCheck(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"{\"ok\":true}"}}],"usage":{"prompt_tokens":120,"completion_tokens":30}}`))
	}))
	defer srv.Close()

	var events []UsageEvent
	c := NewClient(srv.URL, "test-key", srv.Client())
	c.SetProviderLabel("openai")
	c.SetUsageHook("llm", func(ev UsageEvent) {
		events = append(events, ev)
	})

	chat := NewChatClient(c)
	if err := chat.GenerateJSON(context.Background(), "mistral-5-flash", "sys", "usr", nil); err != nil {
		t.Fatalf("GenerateJSON: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("len(events) = %d, want 1", len(events))
	}
	ev := events[0]
	if ev.Role != "llm" || ev.Provider != "openai" || ev.Model != "mistral-5-flash" {
		t.Fatalf("unexpected identity fields: %+v", ev)
	}
	if ev.StatusCode != 200 || ev.InputTokens != 120 || ev.OutputTokens != 30 || ev.Err != nil {
		t.Fatalf("unexpected usage fields: %+v", ev)
	}

	c.SetBudgetCheck(func(ctx context.Context) error {
		return ErrBudgetExceeded
	})
	err := chat.GenerateJSON(context.Background(), "mistral-5-flash", "sys", "usr", nil)
	if err == nil {
		t.Fatal("expected budget error")
	}
	if !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("expected ErrBudgetExceeded, got %v", err)
	}
	var te *model.TransientError
	if !errors.As(err, &te) {
		t.Fatalf("expected TransientError wrapping budget error, got %T: %v", err, err)
	}
}
