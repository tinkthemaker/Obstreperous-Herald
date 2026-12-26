// Package mcp implements a zero-dependency JSON-RPC 2.0 stdio Model Context
// Protocol server backed by an Edition HTTP API instance.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	protocolVersion = "2024-11-05"
	maxScannerBytes = 4 << 20
)

// Config configures the Edition MCP stdio server.
type Config struct {
	BaseURL    string
	Token      string
	HTTPClient *http.Client
	Version    string
}

// Server serves MCP JSON-RPC 2.0 requests over stdio.
type Server struct {
	baseURL string
	token   string
	client  *http.Client
	version string
}

// NewServer creates a Server pointing at cfg.BaseURL.
func NewServer(cfg Config) *Server {
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		base = "http://127.0.0.1:8080"
	}
	ver := strings.TrimSpace(cfg.Version)
	if ver == "" {
		ver = "dev"
	}
	return &Server{
		baseURL: base,
		token:   strings.TrimSpace(cfg.Token),
		client:  client,
		version: ver,
	}
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type toolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

type toolCallParams struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
}

type toolResult struct {
	Content []toolContent `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

type toolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// Serve reads newline-delimited JSON-RPC 2.0 requests from in and writes
// responses to out until EOF or context cancellation.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 0, 64*1024), maxScannerBytes)
	enc := json.NewEncoder(out)

	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal(line, &req); err != nil {
			_ = enc.Encode(rpcResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &rpcError{Code: -32700, Message: "parse error"},
			})
			continue
		}
		// Notifications have no ID and receive no response.
		if len(req.ID) == 0 {
			continue
		}
		resp := s.handle(ctx, req)
		if err := enc.Encode(resp); err != nil {
			return err
		}
	}
	return scanner.Err()
}

func (s *Server) handle(ctx context.Context, req rpcRequest) rpcResponse {
	switch req.Method {
	case "initialize":
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": protocolVersion,
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "edition", "version": s.version},
			},
		}
	case "ping":
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "tools/list":
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{"tools": toolDefinitions()}}
	case "tools/call":
		var params toolCallParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: -32602, Message: "invalid params"},
			}
		}
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: s.callTool(ctx, params)}
	default:
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)},
		}
	}
}

func toolDefinitions() []toolDefinition {
	return []toolDefinition{
		{
			Name:        "edition_latest",
			Description: "Fetch the latest dated Edition Front Page digest (daily or weekly).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"cadence": map[string]any{"type": "string", "enum": []string{"edition", "weekly"}},
				},
			},
		},
		{
			Name:        "edition_search",
			Description: "Search Edition's archive using hybrid FTS5 + semantic search.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"query"},
				"properties": map[string]any{
					"query":    map[string]any{"type": "string"},
					"mode":     map[string]any{"type": "string", "enum": []string{"hybrid", "fts", "semantic"}},
					"scope":    map[string]any{"type": "string", "enum": []string{"all", "topic", "feed", "saved", "social"}},
					"scope_id": map[string]any{"type": "integer", "description": "Required positive feed or topic ID when scope is 'feed' or 'topic'."},
					"limit":    map[string]any{"type": "integer"},
				},
			},
		},
		{
			Name:        "edition_ask",
			Description: "Ask a question over Edition's archive and get quote-verified claims with citations.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"question"},
				"properties": map[string]any{
					"question": map[string]any{"type": "string"},
					"scope":    map[string]any{"type": "string", "enum": []string{"all", "topic", "feed", "saved", "social"}},
					"scope_id": map[string]any{"type": "integer", "description": "Required positive feed or topic ID when scope is 'feed' or 'topic'."},
					"limit":    map[string]any{"type": "integer"},
				},
			},
		},
		{
			Name:        "edition_stream",
			Description: "List stories and articles from Edition's reading stream.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"scope":    map[string]any{"type": "string", "enum": []string{"all", "topic", "feed", "saved", "social"}},
					"scope_id": map[string]any{"type": "integer", "description": "Required positive feed or topic ID when scope is 'feed' or 'topic'."},
					"filter":   map[string]any{"type": "string", "enum": []string{"unread", "all"}},
					"sort":     map[string]any{"type": "string", "enum": []string{"ranked", "chrono"}},
					"limit":    map[string]any{"type": "integer"},
				},
			},
		},
		{
			Name:        "edition_article",
			Description: "Fetch one article by ID including its full extracted text.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"id"},
				"properties": map[string]any{
					"id": map[string]any{"type": "integer"},
				},
			},
		},
		{
			Name:        "edition_compare",
			Description: "Fetch or generate a source comparison for a story cluster.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"cluster_id"},
				"properties": map[string]any{
					"cluster_id": map[string]any{"type": "integer"},
					"generate":   map[string]any{"type": "boolean"},
				},
			},
		},
		{
			Name:        "edition_save_url",
			Description: "Save a web URL to Edition's Read It Later queue.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"url"},
				"properties": map[string]any{
					"url":   map[string]any{"type": "string"},
					"title": map[string]any{"type": "string"},
					"note":  map[string]any{"type": "string"},
				},
			},
		},
	}
}

func (s *Server) callTool(ctx context.Context, params toolCallParams) toolResult {
	args := params.Arguments
	if args == nil {
		args = map[string]any{}
	}
	var (
		method = http.MethodGet
		path   string
		query  = url.Values{}
		body   any
	)

	switch params.Name {
	case "edition_latest":
		path = "/api/editions/latest"
		if c := strArg(args, "cadence"); c != "" {
			query.Set("cadence", c)
		}
	case "edition_search":
		q := strArg(args, "query")
		if q == "" {
			return errResult("query is required")
		}
		sc := strArg(args, "scope")
		scopeID := intArg(args, "scope_id")
		if (sc == "feed" || sc == "topic") && scopeID <= 0 {
			return errResult("positive scope_id is required when scope is 'feed' or 'topic'")
		}
		path = "/api/search"
		query.Set("q", q)
		if m := strArg(args, "mode"); m != "" {
			query.Set("mode", m)
		}
		if sc != "" {
			query.Set("scope", sc)
		}
		if scopeID > 0 {
			query.Set("id", strconv.Itoa(scopeID))
		}
		if lim := intArg(args, "limit"); lim > 0 {
			query.Set("limit", strconv.Itoa(lim))
		}
	case "edition_ask":
		q := strArg(args, "question")
		if q == "" {
			return errResult("question is required")
		}
		sc := strArg(args, "scope")
		scopeID := intArg(args, "scope_id")
		if (sc == "feed" || sc == "topic") && scopeID <= 0 {
			return errResult("positive scope_id is required when scope is 'feed' or 'topic'")
		}
		method = http.MethodPost
		path = "/api/search/ask"
		payload := map[string]any{"question": q}
		if sc != "" {
			payload["scope"] = sc
		}
		if scopeID > 0 {
			payload["scope_id"] = scopeID
		}
		if lim := intArg(args, "limit"); lim > 0 {
			payload["limit"] = lim
		}
		body = payload
	case "edition_stream":
		sc := strArg(args, "scope")
		if sc == "" {
			sc = "all"
		}
		scopeID := intArg(args, "scope_id")
		if (sc == "feed" || sc == "topic") && scopeID <= 0 {
			return errResult("positive scope_id is required when scope is 'feed' or 'topic'")
		}
		path = "/api/stream"
		query.Set("scope", sc)
		if scopeID > 0 {
			query.Set("id", strconv.Itoa(scopeID))
		}
		if f := strArg(args, "filter"); f != "" {
			query.Set("filter", f)
		}
		if so := strArg(args, "sort"); so != "" {
			query.Set("sort", so)
		}
		if lim := intArg(args, "limit"); lim > 0 {
			query.Set("limit", strconv.Itoa(lim))
		}
	case "edition_article":
		id := intArg(args, "id")
		if id <= 0 {
			return errResult("positive id is required")
		}
		path = fmt.Sprintf("/api/articles/%d", id)
	case "edition_compare":
		id := intArg(args, "cluster_id")
		if id <= 0 {
			return errResult("positive cluster_id is required")
		}
		path = fmt.Sprintf("/api/clusters/%d/comparison", id)
		if boolArg(args, "generate") {
			method = http.MethodPost
		}
	case "edition_save_url":
		rawURL := strArg(args, "url")
		if rawURL == "" {
			return errResult("url is required")
		}
		method = http.MethodPost
		path = "/api/saved"
		payload := map[string]any{"url": rawURL, "saved_via": "api"}
		if t := strArg(args, "title"); t != "" {
			payload["title"] = t
		}
		if n := strArg(args, "note"); n != "" {
			payload["note"] = n
		}
		body = payload
	default:
		return errResult(fmt.Sprintf("unknown tool: %s", params.Name))
	}

	target := s.baseURL + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var reqBody io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return errResult(err.Error())
		}
		reqBody = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reqBody)
	if err != nil {
		return errResult(err.Error())
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if s.token != "" {
		req.Header.Set("Authorization", "Bearer "+s.token)
	}

	resp, err := s.client.Do(req)
	if err != nil {
		return errResult(fmt.Sprintf("request failed: %v", err))
	}
	defer resp.Body.Close()
	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return errResult(fmt.Sprintf("read response: %v", err))
	}
	return toolResult{
		Content: []toolContent{{Type: "text", Text: string(respBytes)}},
		IsError: resp.StatusCode >= 400,
	}
}

func errResult(msg string) toolResult {
	return toolResult{Content: []toolContent{{Type: "text", Text: msg}}, IsError: true}
}

func strArg(args map[string]any, key string) string {
	v, ok := args[key].(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(v)
}

func intArg(args map[string]any, key string) int {
	switch v := args[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case json.Number:
		n, _ := v.Int64()
		return int(n)
	default:
		return 0
	}
}

func boolArg(args map[string]any, key string) bool {
	v, ok := args[key].(bool)
	return ok && v
}
