package lunaroute

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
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

func TestQueuedRequestBlockedAfterPriorCallExhaustsBudget(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"{\"ok\":true}"}}],"usage":{"prompt_tokens":100,"completion_tokens":0}}`))
	}))
	defer srv.Close()

	var used atomic.Int64
	c := NewClient(srv.URL, "test-key", srv.Client())
	c.SetMaxConcurrent(1)
	c.SetUsageHook("llm", func(ev UsageEvent) {
		used.Add(int64(ev.InputTokens + ev.OutputTokens))
	})
	c.SetBudgetCheck(func(ctx context.Context) error {
		if used.Load() >= 100 {
			return ErrBudgetExceeded
		}
		return nil
	})

	chat := NewChatClient(c)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			errs[idx] = chat.GenerateJSON(context.Background(), "mistral-5-flash", "sys", "usr", nil)
		}(i)
	}
	wg.Wait()

	if got := hits.Load(); got != 1 {
		t.Fatalf("server hits = %d, want 1 (second queued call must see first call's usage)", got)
	}
	okCount, budgetCount := 0, 0
	for _, err := range errs {
		if err == nil {
			okCount++
		} else if errors.Is(err, ErrBudgetExceeded) {
			budgetCount++
		} else {
			t.Fatalf("unexpected err: %v", err)
		}
	}
	if okCount != 1 || budgetCount != 1 {
		t.Fatalf("okCount=%d budgetCount=%d, want 1 and 1", okCount, budgetCount)
	}
}
