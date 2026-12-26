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
