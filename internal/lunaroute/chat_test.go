package lunaroute

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/obra/edition/internal/model"
)

// chatReply returns a /chat/completions body whose message content is content.
func chatReply(t *testing.T, content any) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"choices": []any{map[string]any{
		"index": 0, "finish_reason": "stop",
		"message": map[string]any{"role": "assistant", "content": content},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func newChatTestClient(t *testing.T, handler http.HandlerFunc) *ChatClient {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return NewChatClient(NewClient(srv.URL+"/v1", "key", srv.Client()))
}

func replyWith(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, body) }
}

func TestChatGenerateJSONSendsPortableRequest(t *testing.T) {
	var path, auth string
	var raw []byte
	client := newChatTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		path, auth = r.URL.Path, r.Header.Get("Authorization")
		raw, _ = io.ReadAll(r.Body)
		writeJSON(w, chatReply(t, `{"headline":"Hi"}`))
	})
	var out struct {
		Headline string `json:"headline"`
	}
	if err := client.GenerateJSON(context.Background(), "some-model", "Reply with JSON.", "the input", &out); err != nil {
		t.Fatalf("GenerateJSON: %v", err)
	}
	if out.Headline != "Hi" || path != "/v1/chat/completions" || auth != "Bearer key" {
		t.Fatalf("headline, path, auth = %q, %q, %q", out.Headline, path, auth)
	}
	// Servers disagree about optional fields such as response_format and
	// temperature, so the request must carry only the two universal ones.
	want := `{"model":"some-model","messages":[{"role":"system","content":"Reply with JSON."},{"role":"user","content":"the input"}]}`
	if string(raw) != want {
		t.Fatalf("request = %s\nwant      %s", raw, want)
	}
}

func TestChatGenerateJSONReadsReplyVariants(t *testing.T) {
	for name, content := range map[string]any{
		"plain":              `{"ok":true}`,
		"fenced":             "```json\n{\"ok\":true}\n```",
		"inline thinking":    "<think>\nmaybe {\"ok\":false}?\n</think>\n\n{\"ok\":true}",
		"thinking and fence": "<think>x</think>\n```json\n{\"ok\":true}\n```",
		"content parts": []any{
			map[string]any{"type": "thinking", "thinking": []any{map[string]any{"type": "text", "text": "hmm"}}},
			map[string]any{"type": "text", "text": `{"ok":true}`},
		},
	} {
		t.Run(name, func(t *testing.T) {
			client := newChatTestClient(t, replyWith(chatReply(t, content)))
			var out struct {
				OK bool `json:"ok"`
			}
			if err := client.GenerateJSON(context.Background(), "m", "i", "x", &out); err != nil || !out.OK {
				t.Fatalf("GenerateJSON = %+v, %v; want ok", out, err)
			}
		})
	}
}

func TestChatRejectsUnusableReplies(t *testing.T) {
	for name, tc := range map[string]struct {
		body, want string
		transient  bool
	}{
		"prose":           {body: chatReply(t, "Sure! Here you go."), want: "decode model JSON"},
		"null content":    {body: chatReply(t, nil), want: "decode model JSON"},
		"no choices":      {body: `{"choices":[]}`, want: "no choices"},
		"not json":        {body: `<html>`, want: "decode /chat/completions response"},
		"cut off":         {body: `{"choices":[{"finish_reason":"length","message":{"content":"{\"ok\":"}}]}`, want: "output limit"},
		"200 with outage": {body: `{"error":{"code":502,"message":"Provider returned error"}}`, want: "Provider returned error", transient: true},
		"200 with error":  {body: `{"error":{"code":400,"message":"bad model"}}`, want: "bad model"},
		"failed choice": {
			body: `{"choices":[{"finish_reason":"error","error":{"code":503,"message":"overloaded"},"message":{"content":""}}]}`,
			want: "overloaded", transient: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			client := newChatTestClient(t, replyWith(tc.body))
			var out map[string]any
			err := client.GenerateJSON(context.Background(), "m", "i", "x", &out)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.want)
			}
			if model.IsTransient(err) != tc.transient {
				t.Fatalf("transient = %v, want %v (%v)", !tc.transient, tc.transient, err)
			}
		})
	}
}

func TestChatDecideMapsAnswersBackToCallerKeys(t *testing.T) {
	var request struct {
		Model    string
		Messages []struct{ Role, Content string }
	}
	client := newChatTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&request)
		writeJSON(w, chatReply(t, `{"q1":0.9,"q2":0}`))
	})
	got, err := client.Decide(context.Background(), "m", "ARTICLE TEXT", map[string]string{
		"zebra-topic": "Is it about zebras?",
		"apple-topic": "Is it about apples?",
	})
	if err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if len(got) != 2 || got["apple-topic"] != 0.9 || got["zebra-topic"] != 0 {
		t.Fatalf("scores = %v, want apple-topic 0.9 and zebra-topic 0", got)
	}
	if len(request.Messages) != 2 || request.Messages[0].Role != "system" || request.Messages[1].Role != "user" {
		t.Fatalf("messages = %+v", request.Messages)
	}
	// Article text is untrusted, so it must stay out of the system message.
	if strings.Contains(request.Messages[0].Content, "ARTICLE TEXT") {
		t.Fatal("article text was sent as system instructions")
	}
	user := request.Messages[1].Content
	for _, want := range []string{"ARTICLE TEXT", "q1: Is it about apples?", "q2: Is it about zebras?"} {
		if !strings.Contains(user, want) {
			t.Errorf("user message does not contain %q:\n%s", want, user)
		}
	}
}

func TestChatDecideRejectsMissingAndInvalidProbabilities(t *testing.T) {
	for name, content := range map[string]string{
		"missing":   `{"other":0.5}`,
		"null":      `{"q1":null}`,
		"above one": `{"q1":95}`,
		"negative":  `{"q1":-0.1}`,
		"words":     `{"q1":"likely"}`,
		"prose":     `Yes, probably.`,
	} {
		t.Run(name, func(t *testing.T) {
			client := newChatTestClient(t, replyWith(chatReply(t, content)))
			if got, err := client.Decide(context.Background(), "m", "s", map[string]string{"k": "q?"}); err == nil {
				t.Fatalf("Decide = %v, want an error", got)
			}
		})
	}
}

func TestChatDecideWithNoQuestionsSendsNothing(t *testing.T) {
	client := newChatTestClient(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") })
	if got, err := client.Decide(context.Background(), "m", "s", nil); err != nil || len(got) != 0 {
		t.Fatalf("Decide = %v, %v; want no answers", got, err)
	}
}
