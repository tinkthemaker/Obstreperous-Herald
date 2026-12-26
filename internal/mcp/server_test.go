package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestServerInitializeListAndCall(t *testing.T) {
	var gotAuth string
	var gotPath string
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path + "?" + r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[{"title":"Test"}]}`))
	}))
	defer apiSrv.Close()

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"edition_search","arguments":{"query":"rust","limit":5}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"unknown/method"}`,
	}, "\n") + "\n"

	var out bytes.Buffer
	srv := NewServer(Config{BaseURL: apiSrv.URL, Token: "ed_test", HTTPClient: apiSrv.Client(), Version: "1.0"})
	if err := srv.Serve(context.Background(), strings.NewReader(input), &out); err != nil {
		t.Fatalf("Serve: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 responses (notification skipped), got %d:\n%s", len(lines), out.String())
	}

	var listResp struct {
		Result struct {
			Tools []toolDefinition `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &listResp); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}
	if len(listResp.Result.Tools) != 7 {
		t.Fatalf("tools count = %d, want 7", len(listResp.Result.Tools))
	}
	if gotAuth != "Bearer ed_test" {
		t.Fatalf("Authorization = %q, want Bearer ed_test", gotAuth)
	}
	if !strings.Contains(gotPath, "/api/search?") || !strings.Contains(gotPath, "q=rust") {
		t.Fatalf("unexpected proxied path: %q", gotPath)
	}

	var errResp struct {
		Error struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(lines[3]), &errResp); err != nil || errResp.Error.Code != -32601 {
		t.Fatalf("expected -32601 for unknown method, got %s", lines[3])
	}
}

func TestServerScopeDefaultsAndScopeIDForwarding(t *testing.T) {
	var requests []string
	var askBody map[string]any
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		if r.URL.Path == "/api/search/ask" {
			_ = json.NewDecoder(r.Body).Decode(&askBody)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer apiSrv.Close()

	srv := NewServer(Config{BaseURL: apiSrv.URL, Token: "ed_test", HTTPClient: apiSrv.Client(), Version: "1.0"})

	res := srv.callTool(context.Background(), toolCallParams{Name: "edition_stream"})
	if res.IsError {
		t.Fatalf("edition_stream default failed: %+v", res)
	}
	res = srv.callTool(context.Background(), toolCallParams{
		Name:      "edition_search",
		Arguments: map[string]any{"query": "sqlite", "scope": "topic", "scope_id": float64(42)},
	})
	if res.IsError {
		t.Fatalf("edition_search topic failed: %+v", res)
	}
	res = srv.callTool(context.Background(), toolCallParams{
		Name:      "edition_stream",
		Arguments: map[string]any{"scope": "feed", "scope_id": float64(7)},
	})
	if res.IsError {
		t.Fatalf("edition_stream feed failed: %+v", res)
	}
	res = srv.callTool(context.Background(), toolCallParams{
		Name:      "edition_ask",
		Arguments: map[string]any{"question": "what changed?", "scope": "topic", "scope_id": float64(42)},
	})
	if res.IsError {
		t.Fatalf("edition_ask topic failed: %+v", res)
	}

	want := []string{
		"GET /api/stream?scope=all",
		"GET /api/search?id=42&q=sqlite&scope=topic",
		"GET /api/stream?id=7&scope=feed",
		"POST /api/search/ask?",
	}
	if len(requests) != len(want) {
		t.Fatalf("requests = %v, want %v", requests, want)
	}
	for i := range want {
		if requests[i] != want[i] {
			t.Fatalf("request[%d] = %q, want %q", i, requests[i], want[i])
		}
	}
	if askBody["scope"] != "topic" || askBody["scope_id"] != float64(42) {
		t.Fatalf("unexpected ask body: %#v", askBody)
	}

	// Missing/zero scope_id for feed/topic must return IsError without hitting HTTP.
	before := len(requests)
	for _, tc := range []toolCallParams{
		{Name: "edition_search", Arguments: map[string]any{"query": "sqlite", "scope": "topic"}},
		{Name: "edition_ask", Arguments: map[string]any{"question": "why?", "scope": "feed", "scope_id": float64(0)}},
		{Name: "edition_stream", Arguments: map[string]any{"scope": "topic"}},
	} {
		errRes := srv.callTool(context.Background(), tc)
		if !errRes.IsError {
			t.Fatalf("expected error for %s without positive scope_id, got %+v", tc.Name, errRes)
		}
	}
	if len(requests) != before {
		t.Fatalf("expected no HTTP calls for missing scope_id, got %v", requests[before:])
	}
}
