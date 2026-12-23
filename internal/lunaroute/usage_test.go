package lunaroute

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/obra/edition/internal/model"
)

var (
	_ model.MeteredTextGenerator = (*Client)(nil)
	_ model.MeteredTextGenerator = (*ChatClient)(nil)
)

func newUsageTestClients(t *testing.T, handler http.HandlerFunc) map[string]model.MeteredTextGenerator {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	client := NewClient(srv.URL+"/v1", "key", srv.Client())
	return map[string]model.MeteredTextGenerator{"responses": client, "chat": NewChatClient(client)}
}

func TestGenerateJSONReportsUsage(t *testing.T) {
	for content, wantErr := range map[string]bool{`{\"ok\":true}`: false, `not JSON`: true} {
		clients := newUsageTestClients(t, func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/responses") {
				writeJSON(w, `{"output":[{"type":"message","content":[{"type":"output_text","text":"`+content+`"}]}],"usage":{"input_tokens":123,"output_tokens":4}}`)
				return
			}
			writeJSON(w, `{"choices":[{"finish_reason":"stop","message":{"content":"`+content+`"}}],"usage":{"prompt_tokens":123,"completion_tokens":4}}`)
		})
		for name, client := range clients {
			var out map[string]any
			usage, err := client.GenerateJSONWithUsage(context.Background(), "m", "i", "x", &out)
			if usage.InputTokens != 123 || (err != nil) != wantErr {
				t.Errorf("%s, reply %s: usage = %+v, err = %v", name, content, usage, err)
			}
		}
	}
}

func TestUnusualUsageDoesNotFailTheReply(t *testing.T) {
	for usage, want := range map[string]int{`[]`: 0, `null`: 0, `"n/a"`: 0, `{}`: 0,
		`{"input_tokens":null,"prompt_tokens":null}`: 0, `{"input_tokens":"9","prompt_tokens":"9"}`: 0,
		`{"input_tokens":812.0,"prompt_tokens":812.0}`: 812} {
		clients := newUsageTestClients(t, func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, `{"output":[{"type":"message","content":[{"type":"output_text","text":"{}"}]}],
				"choices":[{"finish_reason":"stop","message":{"content":"{}"}}],"usage":`+usage+`}`)
		})
		for name, client := range clients {
			got, err := client.GenerateJSONWithUsage(context.Background(), "m", "i", "x", nil)
			if err != nil || got.InputTokens != want {
				t.Errorf("%s, usage %s: tokens = %d, err = %v; want %d", name, usage, got.InputTokens, err, want)
			}
		}
	}
}

func TestInputTooLongErrors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{"LunaRoute", 400, `{"error":{"code":"input_too_long"}}`, true},
		{"OpenAI", 400, `{"error":{"code":"context_length_exceeded","message":"This model's maximum context length is 8192 tokens."}}`, true},
		{"llama.cpp", 400, `{"error":{"message":"the request exceeds the available context size"}}`, true},
		{"after the logged part", 400, `{"error":"` + strings.Repeat("x", 300) + ` maximum context"}`, true},
		{"body too large", 413, `nope`, true},
		{"error inside a success", 200, `{"error":{"code":400,"message":"maximum context length is 4096"}}`, true},
		{"other bad request", 400, `{"error":"unknown model"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clients := newUsageTestClients(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			if tc.status == http.StatusOK {
				delete(clients, "responses") // Only gateways of chat models do this.
			}
			for name, client := range clients {
				err := client.GenerateJSON(context.Background(), "m", "i", "x", nil)
				if err == nil || errors.Is(err, model.ErrInputTooLong) != tc.want {
					t.Errorf("%s err = %v, too long = %v, want %v", name, err, !tc.want, tc.want)
				}
			}
		})
	}
}
