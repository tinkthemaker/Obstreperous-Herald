// Package lunaroute provides a typed HTTP client for the LunaRoute AI gateway
// and for other providers that speak the same request shapes, such as Ollama.
//
// The client speaks the /embeddings, /systemone, and /responses endpoints, and
// ChatClient adds /chat/completions for general OpenAI-compatible servers. It
// retries transient rate-limit and upstream failures, fails fast on quota
// exhaustion and access errors, and bounds the number of concurrently
// in-flight HTTP requests per client.
package lunaroute

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/obra/edition/internal/model"
)

const (
	defaultHTTPTimeout    = 5 * time.Minute
	defaultMaxConcurrent  = 8
	maxAttempts           = 5
	initialRetryBackoff   = 100 * time.Millisecond
	maxRetryBackoff       = 5 * time.Second
	errorBodySnippetLimit = 200
)

// maxRetryAfter caps how long one retry waits on a Retry-After header. A
// longer requested wait means the window is closed, so the call fails instead
// of holding a job worker.
const maxRetryAfter = 60 * time.Second

// ErrBudgetExceeded aliases model.ErrBudgetExceeded. Clients wrap it as
// transient so background jobs pause and resume after UTC midnight instead of
// dead-lettering.
var ErrBudgetExceeded = model.ErrBudgetExceeded

// UsageEvent describes one completed logical AI call (across internal retries).
type UsageEvent struct {
	Role         string
	Provider     string
	Model        string
	StatusCode   int
	InputTokens  int
	OutputTokens int
	LatencyMs    int64
	Err          error
}

// UsageHook records completed AI requests.
type UsageHook func(UsageEvent)

// BudgetCheck returns an error (typically ErrBudgetExceeded) when the caller
// should not send another AI request.
type BudgetCheck func(context.Context) error

// Client is a LunaRoute API client. It is safe for concurrent use.
type Client struct {
	baseURL    string
	apiKey     string
	httpClient *http.Client
	// sem bounds in-flight HTTP requests; tests in this package may resize it.
	sem chan struct{}
	// label prefixes every error this client returns, so a failure names the
	// provider that produced it.
	label       string
	role        string
	usageHook   UsageHook
	budgetCheck BudgetCheck
}

// NewClient returns a client for baseURL, which must include the API version
// prefix (for example https://gw.lunaroute.com/v1). A nil httpClient uses a
// client with a 5-minute timeout so -background response models do not time out.
func NewClient(baseURL, apiKey string, httpClient *http.Client) *Client {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultHTTPTimeout}
	}
	return &Client{
		baseURL:    strings.TrimRight(baseURL, "/"),
		apiKey:     apiKey,
		httpClient: httpClient,
		sem:        make(chan struct{}, defaultMaxConcurrent),
		label:      "lunaroute",
	}
}

// SetProviderLabel sets the provider name used as the error prefix, for
// example "ollama". Call it before the client is shared.
func (c *Client) SetProviderLabel(label string) {
	c.label = label
}

// errorf builds an error prefixed with the client's provider label.
func (c *Client) errorf(format string, args ...any) error {
	return fmt.Errorf(c.label+": "+format, args...)
}

// SetMaxConcurrent bounds the client's in-flight HTTP requests to n (at least
// one). Call it before the client is shared.
func (c *Client) SetMaxConcurrent(n int) {
	if n < 1 {
		n = 1
	}
	c.sem = make(chan struct{}, n)
}

// SetUsageHook attaches a telemetry callback invoked once per logical request
// with the role, provider label, model, status, token usage, and latency.
func (c *Client) SetUsageHook(role string, hook UsageHook) {
	c.role = role
	c.usageHook = hook
}

// SetBudgetCheck installs a pre-flight budget check called before each request.
// Errors are wrapped as transient so jobs delay rather than dead-lettering.
func (c *Client) SetBudgetCheck(fn BudgetCheck) {
	c.budgetCheck = fn
}

// do sends one JSON POST to path and returns the body of a successful
// response, retrying transient failures up to maxAttempts total attempts.
// Budget checks run inside the concurrency slot and usage is emitted before
// releasing the slot so queued requests observe preceding charges.
func (c *Client) do(ctx context.Context, path string, payload any) ([]byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, c.errorf("encode %s request: %w", path, err)
	}
	modelName := extractRequestModel(body)
	url := c.baseURL + path
	started := time.Now()

	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		final := attempt == maxAttempts
		respBody, status, header, err, retryable := c.attempt(ctx, url, body, modelName, started, final)
		if err == nil {
			return respBody, nil
		}
		if !retryable {
			return nil, err
		}
		lastErr = err
		if final {
			break
		}

		delay := retryBackoff(attempt)
		if d, ok := parseRetryAfter(header.Get("Retry-After")); ok {
			if d > maxRetryAfter {
				tooLongErr := fmt.Errorf("%w (Retry-After %s exceeds %s; not retried)", err, d.Round(time.Second), maxRetryAfter)
				c.emitUsage(modelName, status, nil, time.Since(started), tooLongErr)
				return nil, tooLongErr
			}
			delay = d
		}
		if err := sleepContext(ctx, delay); err != nil {
			if errors.Is(err, context.Canceled) {
				c.emitUsage(modelName, status, nil, time.Since(started), err)
				return nil, err
			}
			waitErr := fmt.Errorf("%w (%w while waiting to retry)", lastErr, err)
			c.emitUsage(modelName, status, nil, time.Since(started), waitErr)
			return nil, waitErr
		}
	}
	return nil, lastErr
}

// attempt acquires the concurrency slot, verifies budget while admitted, runs
// one HTTP request, and emits terminal usage before releasing the slot.
func (c *Client) attempt(ctx context.Context, url string, body []byte, modelName string, started time.Time, final bool) ([]byte, int, http.Header, error, bool) {
	select {
	case c.sem <- struct{}{}:
	case <-ctx.Done():
		err := transportError(ctx, c.errorf("wait to POST %s: %w", url, ctx.Err()))
		c.emitUsage(modelName, 0, nil, time.Since(started), err)
		return nil, 0, nil, err, false
	}
	defer func() { <-c.sem }()

	if c.budgetCheck != nil {
		if err := c.budgetCheck(ctx); err != nil {
			budgetErr := &model.TransientError{Err: c.errorf("%w", err)}
			c.emitUsage(modelName, 0, nil, time.Since(started), budgetErr)
			return nil, 0, nil, budgetErr, false
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		buildErr := c.errorf("build POST %s: %w", url, err)
		c.emitUsage(modelName, 0, nil, time.Since(started), buildErr)
		return nil, 0, nil, buildErr, false
	}
	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		txErr := transportError(ctx, c.errorf("POST %s: %w", url, err))
		c.emitUsage(modelName, 0, nil, time.Since(started), txErr)
		return nil, 0, nil, txErr, false
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		readErr := transportError(ctx, c.errorf("read POST %s response: %w", url, err))
		c.emitUsage(modelName, resp.StatusCode, nil, time.Since(started), readErr)
		return nil, resp.StatusCode, resp.Header, readErr, false
	}
	if resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices {
		c.emitUsage(modelName, resp.StatusCode, respBody, time.Since(started), nil)
		return respBody, resp.StatusCode, resp.Header, nil, false
	}

	apiErr := c.apiError(url, resp.StatusCode, respBody)
	if isTransientStatus(resp.StatusCode) {
		apiErr = &model.TransientError{Err: apiErr}
	}
	retryable := isRetryableStatus(resp.StatusCode) && !isQuotaExhausted(resp.StatusCode, respBody)
	if !retryable || final {
		c.emitUsage(modelName, resp.StatusCode, nil, time.Since(started), apiErr)
	}
	return nil, resp.StatusCode, resp.Header, apiErr, retryable
}

func (c *Client) emitUsage(modelName string, status int, respBody []byte, elapsed time.Duration, err error) {
	if c.usageHook == nil {
		return
	}
	inTok, outTok := 0, 0
	if len(respBody) > 0 {
		var envelope struct {
			Usage json.RawMessage `json:"usage"`
		}
		if json.Unmarshal(respBody, &envelope) == nil && len(envelope.Usage) > 0 {
			inTok = reportedTokens(envelope.Usage, "input_tokens")
			if inTok == 0 {
				inTok = reportedTokens(envelope.Usage, "prompt_tokens")
			}
			outTok = reportedTokens(envelope.Usage, "output_tokens")
			if outTok == 0 {
				outTok = reportedTokens(envelope.Usage, "completion_tokens")
			}
		}
	}
	c.usageHook(UsageEvent{
		Role:         c.role,
		Provider:     c.label,
		Model:        modelName,
		StatusCode:   status,
		InputTokens:  inTok,
		OutputTokens: outTok,
		LatencyMs:    elapsed.Milliseconds(),
		Err:          err,
	})
}

func extractRequestModel(body []byte) string {
	var envelope struct {
		Model string `json:"model"`
	}
	if json.Unmarshal(body, &envelope) == nil {
		return envelope.Model
	}
	return ""
}

// postJSON encodes request, POSTs it to path, and decodes the response into
// response.
func (c *Client) postJSON(ctx context.Context, path string, request, response any) error {
	body, err := c.do(ctx, path, request)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, response); err != nil {
		return c.errorf("decode %s response: %w", path, err)
	}
	return nil
}

// transportError marks a connection failure or timeout as transient. A canceled
// caller is not a provider failure, so its error is returned unchanged.
func transportError(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.Canceled) {
		return err
	}
	return &model.TransientError{Err: err}
}

// apiError describes a failed response. Access and plan failures name their
// class so operators can tell them from outages, and quota bodies are not
// echoed because providers put the account name in them.
func (c *Client) apiError(url string, status int, body []byte) error {
	switch {
	case isQuotaExhausted(status, body):
		return c.errorf("POST %s: HTTP %d: usage limit reached (quota exhausted; not retried)", url, status)
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return c.errorf("POST %s: HTTP %d: access denied, check the API key and plan: %s", url, status, errorBodySnippet(body))
	case status == http.StatusPaymentRequired:
		return c.errorf("POST %s: HTTP %d: plan or payment required: %s", url, status, errorBodySnippet(body))
	default:
		err := c.errorf("POST %s: HTTP %d: %s", url, status, errorBodySnippet(body))
		if status == http.StatusRequestEntityTooLarge ||
			status != http.StatusTooManyRequests && saysInputTooLong(string(body)) {
			return &inputTooLongError{err: err}
		}
		return err
	}
}

// inputTooLongError marks a provider error as model.ErrInputTooLong without
// changing its text.
type inputTooLongError struct{ err error }

func (e *inputTooLongError) Error() string   { return e.err.Error() }
func (e *inputTooLongError) Unwrap() []error { return []error{e.err, model.ErrInputTooLong} }

// saysInputTooLong reports whether a provider's error text means the input
// does not fit the model. Every provider words this its own way.
func saysInputTooLong(text string) bool {
	text = strings.ToLower(text)
	for _, phrase := range []string{
		"input_too_long", "max_input_tokens",
		"context length", "context_length", "maximum context",
		"context size", "context_size", "context window",
		"prompt is too long",
	} {
		if strings.Contains(text, phrase) {
			return true
		}
	}
	return false
}

// isQuotaExhausted reports a 429 that will not clear within a retry window,
// such as Ollama's "you have reached your weekly usage limit".
func isQuotaExhausted(status int, body []byte) bool {
	if status != http.StatusTooManyRequests {
		return false
	}
	msg := strings.ToLower(string(body))
	return strings.Contains(msg, "usage limit") || strings.Contains(msg, "quota")
}

// isTransientStatus reports whether a job that failed with status is worth
// retrying for days. Access and plan errors count because an operator can fix
// them, for example by replacing a rotated key.
func isTransientStatus(status int) bool {
	switch status {
	case http.StatusUnauthorized,
		http.StatusPaymentRequired,
		http.StatusForbidden,
		http.StatusRequestTimeout,
		http.StatusTooManyRequests:
		return true
	default:
		return status >= http.StatusInternalServerError
	}
}

// isRetryableStatus reports whether the client itself retries status within
// one call.
func isRetryableStatus(status int) bool {
	switch status {
	case http.StatusTooManyRequests,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

// retryBackoff returns jittered exponential backoff for a failed attempt.
// attempt is 1-based: 100ms after the first failure, doubling to a 5s cap,
// with +/-25% jitter.
func retryBackoff(attempt int) time.Duration {
	base := initialRetryBackoff
	for i := 1; i < attempt; i++ {
		base *= 2
		if base >= maxRetryBackoff {
			base = maxRetryBackoff
			break
		}
	}
	jitter := 0.75 + rand.Float64()*0.5
	return time.Duration(float64(base) * jitter)
}

// parseRetryAfter parses a Retry-After header value in either integer seconds
// or HTTP-date form. A past HTTP-date or a negative seconds value yields zero.
func parseRetryAfter(value string) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	if seconds, err := strconv.Atoi(value); err == nil {
		if seconds < 0 {
			seconds = 0
		}
		return time.Duration(seconds) * time.Second, true
	}
	if at, err := http.ParseTime(value); err == nil {
		delay := time.Until(at)
		if delay < 0 {
			delay = 0
		}
		return delay, true
	}
	return 0, false
}

func sleepContext(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func errorBodySnippet(body []byte) string {
	snippet := strings.TrimSpace(string(body))
	if snippet == "" {
		return "(empty body)"
	}
	if len(snippet) > errorBodySnippetLimit {
		snippet = snippet[:errorBodySnippetLimit] + "..."
	}
	return snippet
}
