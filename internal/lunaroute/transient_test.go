package lunaroute

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/obra/edition/internal/model"
)

func decideOnce(ctx context.Context, c *Client) error {
	_, err := c.Decide(ctx, "m", "state", map[string]string{"a": "?"})
	return err
}

func TestProviderFailuresAreMarkedTransient(t *testing.T) {
	cases := []struct {
		name   string
		status int
		header map[string]string
		body   string
		want   bool
	}{
		{name: "400 bad request", status: 400},
		{name: "404 unknown model", status: 404},
		{name: "422 validation", status: 422},
		{name: "401 rejected key", status: 401, want: true},
		{name: "402 payment required", status: 402, want: true},
		{name: "403 forbidden", status: 403, want: true},
		{name: "408 request timeout", status: 408, want: true},
		{name: "429 exhausted quota", status: 429, body: `{"error":"weekly usage limit"}`, want: true},
		{name: "429 long Retry-After", status: 429, header: map[string]string{"Retry-After": "3600"}, want: true},
		{name: "429 after client retries", status: 429, header: map[string]string{"Retry-After": "0"}, want: true},
		{name: "500 server error", status: 500, want: true},
		{name: "503 after client retries", status: 503, header: map[string]string{"Retry-After": "0"}, want: true},
		{name: "529 overloaded", status: 529, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, _ := countingServer(t, tc.status, tc.header, tc.body)
			err := decideOnce(context.Background(), NewClient(srv.URL, "k", nil))
			if err == nil {
				t.Fatal("Decide succeeded, want an error")
			}
			if got := model.IsTransient(err); got != tc.want {
				t.Errorf("IsTransient(%v) = %v, want %v", err, got, tc.want)
			}
		})
	}
}

func TestInvalidModelOutputIsNotTransient(t *testing.T) {
	srv, _ := countingServer(t, http.StatusOK, nil,
		`{"output":[{"type":"message","content":[{"type":"output_text","text":"not json"}]}]}`)
	var out map[string]any
	err := NewClient(srv.URL, "k", nil).GenerateJSON(context.Background(), "m", "i", "in", &out)
	if err == nil || model.IsTransient(err) {
		t.Fatalf("GenerateJSON error = %v, transient = %v; want a non-transient error", err, model.IsTransient(err))
	}
}

func TestConnectionFailuresAreTransient(t *testing.T) {
	t.Run("refused", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		srv.Close()
		if err := decideOnce(context.Background(), NewClient(srv.URL, "k", nil)); !model.IsTransient(err) {
			t.Fatalf("refused connection: error %v is not transient", err)
		}
	})
	t.Run("truncated body", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, "{")
		}))
		defer srv.Close()
		if err := decideOnce(context.Background(), NewClient(srv.URL, "k", nil)); !model.IsTransient(err) {
			t.Fatalf("truncated body: error %v is not transient", err)
		}
	})
}

// hangingServer accepts requests and never answers until the test ends.
func hangingServer(t *testing.T) *httptest.Server {
	t.Helper()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) { <-release }))
	t.Cleanup(func() { close(release); srv.Close() })
	return srv
}

func TestTimeoutIsTransientButCancellationIsNot(t *testing.T) {
	srv := hangingServer(t)
	client := NewClient(srv.URL, "k", nil)

	deadline, cancelDeadline := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancelDeadline()
	if err := decideOnce(deadline, client); !model.IsTransient(err) {
		t.Errorf("deadline exceeded: error %v is not transient", err)
	}

	slow := NewClient(srv.URL, "k", &http.Client{Timeout: 50 * time.Millisecond})
	if err := decideOnce(context.Background(), slow); !model.IsTransient(err) {
		t.Errorf("client timeout: error %v is not transient", err)
	}

	canceled, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	if err := decideOnce(canceled, client); err == nil || model.IsTransient(err) {
		t.Errorf("caller cancellation: error %v, want a non-transient error", err)
	}
}

// A caller deadline that expires while the client waits, either to retry a
// failing provider or for a free request slot, is still a provider problem.
func TestDeadlineWhileWaitingIsTransient(t *testing.T) {
	t.Run("retry backoff", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer srv.Close()
		client := NewClient(srv.URL, "k", nil)

		deadline, cancelDeadline := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancelDeadline()
		if err := decideOnce(deadline, client); !model.IsTransient(err) || !strings.Contains(err.Error(), "503") {
			t.Errorf("deadline during backoff: error %v, want transient and naming the 503", err)
		}
		canceled, cancel := context.WithCancel(context.Background())
		time.AfterFunc(300*time.Millisecond, cancel)
		if err := decideOnce(canceled, client); err == nil || model.IsTransient(err) {
			t.Errorf("cancellation during backoff: error %v, want a non-transient error", err)
		}
	})
	t.Run("request slot", func(t *testing.T) {
		client := NewClient("http://127.0.0.1:0", "k", nil)
		client.SetMaxConcurrent(1)
		client.sem <- struct{}{}
		deadline, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		if err := decideOnce(deadline, client); !model.IsTransient(err) {
			t.Errorf("deadline waiting for a slot: error %v is not transient", err)
		}
	})
}
