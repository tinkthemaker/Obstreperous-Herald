package service

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/feeds"
	"github.com/obra/edition/internal/jobs"
	"github.com/obra/edition/internal/model"
	"github.com/obra/edition/internal/social"
)

const (
	WebhookEventEditionGenerated = "edition.generated"
	WebhookEventStoryBreaking    = "story.breaking"
	WebhookEventTopicMatched     = "topic.matched"
	WebhookEventArticleSaved     = "article.saved"
	WebhookEventFeedFailing      = "feed.failing"
	WebhookEventTest             = "webhook.test"
)

var allowedWebhookEvents = map[string]struct{}{
	WebhookEventEditionGenerated: {},
	WebhookEventStoryBreaking:    {},
	WebhookEventTopicMatched:     {},
	WebhookEventArticleSaved:     {},
	WebhookEventFeedFailing:      {},
}

// WebhookDeliverPayload is the queued job payload for one webhook delivery.
type WebhookDeliverPayload struct {
	WebhookID   int64  `json:"webhook_id"`
	DeliveryID  string `json:"delivery_id"`
	Event       string `json:"event"`
	PayloadJSON string `json:"payload_json"`
}

// WebhookEmitOptions carries optional event metadata for webhook filtering.
type WebhookEmitOptions struct {
	TopicID            int64
	IndependentSources int
}

// WebhookCreateInput describes a new webhook subscription.
type WebhookCreateInput struct {
	Name                  string   `json:"name"`
	URL                   string   `json:"url"`
	Secret                string   `json:"secret"`
	Events                []string `json:"events"`
	TopicID               *int64   `json:"topic_id"`
	MinIndependentSources int      `json:"min_independent_sources"`
	Enabled               *bool    `json:"enabled"`
}

// WebhookUpdate describes a partial update to an existing webhook.
type WebhookUpdate struct {
	Name                  *string
	URL                   *string
	Secret                *string
	ClearSecret           bool
	Events                []string
	TopicID               *int64
	ClearTopicID          bool
	MinIndependentSources *int
	Enabled               *bool
}

// WebhookService manages outbound signed webhook subscriptions and deliveries.
type WebhookService struct {
	db         *db.DB
	httpClient *http.Client
	queue      model.JobEnqueuer
}

// NewWebhookService builds a WebhookService. httpClient should be SSRF-safe.
func NewWebhookService(d *db.DB, httpClient *http.Client, queue model.JobEnqueuer) *WebhookService {
	if httpClient == nil {
		httpClient = feeds.NewSafeHTTPClient(15*time.Second, false)
	}
	return &WebhookService{db: d, httpClient: httpClient, queue: queue}
}

func validateWebhookEvents(events []string) ([]string, error) {
	if len(events) == 0 {
		return nil, fmt.Errorf("%w: at least one event is required", ErrInvalidInput)
	}
	out := make([]string, 0, len(events))
	seen := make(map[string]struct{}, len(events))
	for _, ev := range events {
		ev = strings.TrimSpace(ev)
		if _, ok := allowedWebhookEvents[ev]; !ok {
			return nil, fmt.Errorf("%w: unsupported webhook event %q", ErrInvalidInput, ev)
		}
		if _, dup := seen[ev]; dup {
			continue
		}
		seen[ev] = struct{}{}
		out = append(out, ev)
	}
	slices.Sort(out)
	return out, nil
}

func scanWebhook(row rowScanner) (*model.Webhook, []byte, error) {
	var (
		wh         model.Webhook
		secretEnc  []byte
		eventsJSON string
	)
	if err := row.Scan(
		&wh.ID, &wh.Name, &wh.URL, &secretEnc, &eventsJSON,
		&wh.TopicID, &wh.MinIndependentSources, &wh.Enabled,
		&wh.LastStatus, &wh.LastError, db.ScanNullTime(&wh.LastDeliveredAt),
		&wh.FailureCount, db.ScanTime(&wh.CreatedAt), db.ScanTime(&wh.UpdatedAt),
	); err != nil {
		return nil, nil, err
	}
	wh.HasSecret = len(secretEnc) > 0
	if err := json.Unmarshal([]byte(eventsJSON), &wh.Events); err != nil {
		wh.Events = []string{}
	}
	return &wh, secretEnc, nil
}

const webhookSelectSQL = `
	SELECT id, name, url, secret_enc, events_json, topic_id, min_independent_sources,
	       enabled, last_status, COALESCE(last_error, ''), last_delivered_at,
	       failure_count, created_at, updated_at
	FROM webhooks`

// List returns all configured webhooks without exposing signing secrets.
func (s *WebhookService) List(ctx context.Context) ([]model.Webhook, error) {
	rows, err := s.db.Query(ctx, webhookSelectSQL+` ORDER BY id ASC`)
	if err != nil {
		return nil, fmt.Errorf("list webhooks: %w", err)
	}
	defer rows.Close()

	out := make([]model.Webhook, 0)
	for rows.Next() {
		wh, _, err := scanWebhook(rows)
		if err != nil {
			return nil, fmt.Errorf("scan webhook: %w", err)
		}
		out = append(out, *wh)
	}
	return out, rows.Err()
}

// Create validates and stores a new outbound webhook subscription.
func (s *WebhookService) Create(ctx context.Context, input WebhookCreateInput) (*model.Webhook, error) {
	safeURL := feeds.SafeHTTPURL(strings.TrimSpace(input.URL))
	if safeURL == "" {
		return nil, fmt.Errorf("%w: webhook url must be http or https", ErrInvalidInput)
	}
	events, err := validateWebhookEvents(input.Events)
	if err != nil {
		return nil, err
	}
	if input.MinIndependentSources < 0 {
		return nil, fmt.Errorf("%w: min_independent_sources must not be negative", ErrInvalidInput)
	}
	if input.TopicID != nil {
		if err := s.verifyTopic(ctx, *input.TopicID); err != nil {
			return nil, err
		}
	}
	var secretEnc []byte
	if sec := strings.TrimSpace(input.Secret); sec != "" {
		secretEnc, err = s.encryptSecret(ctx, sec)
		if err != nil {
			return nil, err
		}
	}
	eventsBytes, _ := json.Marshal(events)
	enabled := true
	if input.Enabled != nil {
		enabled = *input.Enabled
	}
	now := db.Now()
	wh, _, err := scanWebhook(s.db.WriteQueryRow(ctx, `
		INSERT INTO webhooks (
			name, url, secret_enc, events_json, topic_id, min_independent_sources,
			enabled, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		RETURNING id, name, url, secret_enc, events_json, topic_id, min_independent_sources,
		          enabled, last_status, COALESCE(last_error, ''), last_delivered_at,
		          failure_count, created_at, updated_at`,
		strings.TrimSpace(input.Name), safeURL, secretEnc, string(eventsBytes),
		input.TopicID, input.MinIndependentSources, enabled, now, now,
	))
	if err != nil {
		return nil, fmt.Errorf("create webhook: %w", err)
	}
	return wh, nil
}

// Update applies a partial update to an existing webhook subscription.
func (s *WebhookService) Update(ctx context.Context, id int64, patch WebhookUpdate) (*model.Webhook, error) {
	wh, secretEnc, err := scanWebhook(s.db.QueryRow(ctx, webhookSelectSQL+` WHERE id = ?`, id))
	if errors.Is(err, db.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load webhook %d: %w", id, err)
	}
	if patch.Name != nil {
		wh.Name = strings.TrimSpace(*patch.Name)
	}
	if patch.URL != nil {
		safeURL := feeds.SafeHTTPURL(strings.TrimSpace(*patch.URL))
		if safeURL == "" {
			return nil, fmt.Errorf("%w: webhook url must be http or https", ErrInvalidInput)
		}
		wh.URL = safeURL
	}
	if patch.ClearSecret {
		secretEnc = nil
	} else if patch.Secret != nil {
		sec := strings.TrimSpace(*patch.Secret)
		if sec == "" {
			secretEnc = nil
		} else {
			secretEnc, err = s.encryptSecret(ctx, sec)
			if err != nil {
				return nil, err
			}
		}
	}
	if patch.Events != nil {
		wh.Events, err = validateWebhookEvents(patch.Events)
		if err != nil {
			return nil, err
		}
	}
	if patch.ClearTopicID {
		wh.TopicID = nil
	} else if patch.TopicID != nil {
		if err := s.verifyTopic(ctx, *patch.TopicID); err != nil {
			return nil, err
		}
		wh.TopicID = patch.TopicID
	}
	if patch.MinIndependentSources != nil {
		if *patch.MinIndependentSources < 0 {
			return nil, fmt.Errorf("%w: min_independent_sources must not be negative", ErrInvalidInput)
		}
		wh.MinIndependentSources = *patch.MinIndependentSources
	}
	if patch.Enabled != nil {
		wh.Enabled = *patch.Enabled
	}
	eventsBytes, _ := json.Marshal(wh.Events)
	updated, _, err := scanWebhook(s.db.WriteQueryRow(ctx, `
		UPDATE webhooks
		SET name = ?, url = ?, secret_enc = ?, events_json = ?, topic_id = ?,
		    min_independent_sources = ?, enabled = ?, updated_at = ?
		WHERE id = ?
		RETURNING id, name, url, secret_enc, events_json, topic_id, min_independent_sources,
		          enabled, last_status, COALESCE(last_error, ''), last_delivered_at,
		          failure_count, created_at, updated_at`,
		wh.Name, wh.URL, secretEnc, string(eventsBytes), wh.TopicID,
		wh.MinIndependentSources, wh.Enabled, db.Now(), id,
	))
	if errors.Is(err, db.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("update webhook %d: %w", id, err)
	}
	return updated, nil
}

// Delete removes a webhook subscription.
func (s *WebhookService) Delete(ctx context.Context, id int64) error {
	res, err := s.db.Exec(ctx, `DELETE FROM webhooks WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete webhook %d: %w", id, err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

// SendTest enqueues (or delivers synchronously if no queue is configured) a
// webhook.test event to verify signing and connectivity.
func (s *WebhookService) SendTest(ctx context.Context, id int64) (string, error) {
	wh, _, err := scanWebhook(s.db.QueryRow(ctx, webhookSelectSQL+` WHERE id = ?`, id))
	if errors.Is(err, db.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("load webhook %d: %w", id, err)
	}
	deliveryID := newDeliveryID()
	payloadBytes, _ := json.Marshal(model.WebhookEventPayload{
		ID:         deliveryID,
		Event:      WebhookEventTest,
		OccurredAt: db.Now(),
		Data:       map[string]any{"webhook_id": wh.ID, "name": wh.Name},
	})
	if s.queue != nil {
		if err := s.queue.Enqueue(ctx, jobs.KindWebhookDeliver, fmt.Sprintf("webhook:%d:%s", wh.ID, deliveryID), WebhookDeliverPayload{
			WebhookID:   wh.ID,
			DeliveryID:  deliveryID,
			Event:       WebhookEventTest,
			PayloadJSON: string(payloadBytes),
		}); err != nil {
			return "", fmt.Errorf("enqueue test webhook: %w", err)
		}
		return deliveryID, nil
	}
	if err := s.Deliver(ctx, WebhookDeliverPayload{
		WebhookID:   wh.ID,
		DeliveryID:  deliveryID,
		Event:       WebhookEventTest,
		PayloadJSON: string(payloadBytes),
	}); err != nil {
		return deliveryID, err
	}
	return deliveryID, nil
}

// Emit enqueues deliveries to every enabled webhook subscribed to eventType
// that matches opts. dedupeKey ensures each logical event fires at most once
// per webhook.
func (s *WebhookService) Emit(ctx context.Context, eventType, dedupeKey string, data any, opts WebhookEmitOptions) error {
	if s.queue == nil {
		return nil
	}
	rows, err := s.db.Query(ctx, webhookSelectSQL+` WHERE enabled = 1`)
	if err != nil {
		return fmt.Errorf("load enabled webhooks: %w", err)
	}
	defer rows.Close()

	matched := make([]model.Webhook, 0)
	for rows.Next() {
		wh, _, err := scanWebhook(rows)
		if err != nil {
			return fmt.Errorf("scan webhook: %w", err)
		}
		if !slices.Contains(wh.Events, eventType) {
			continue
		}
		if wh.TopicID != nil && (opts.TopicID <= 0 || *wh.TopicID != opts.TopicID) {
			continue
		}
		if wh.MinIndependentSources > 0 && eventType == WebhookEventStoryBreaking && opts.IndependentSources < wh.MinIndependentSources {
			continue
		}
		matched = append(matched, *wh)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(matched) == 0 {
		return nil
	}

	now := db.Now()
	for _, wh := range matched {
		if dedupeKey != "" {
			res, err := s.db.Exec(ctx, `
				INSERT OR IGNORE INTO webhook_sent_events (webhook_id, dedupe_key, sent_at)
				VALUES (?, ?, ?)`, wh.ID, dedupeKey, now)
			if err != nil {
				return fmt.Errorf("dedupe webhook event: %w", err)
			}
			if n, _ := res.RowsAffected(); n == 0 {
				continue
			}
		}
		deliveryID := newDeliveryID()
		payloadBytes, err := json.Marshal(model.WebhookEventPayload{
			ID:         deliveryID,
			Event:      eventType,
			OccurredAt: now,
			Data:       data,
		})
		if err != nil {
			return fmt.Errorf("marshal webhook payload: %w", err)
		}
		if err := s.queue.Enqueue(ctx, jobs.KindWebhookDeliver, fmt.Sprintf("webhook:%d:%s", wh.ID, deliveryID), WebhookDeliverPayload{
			WebhookID:   wh.ID,
			DeliveryID:  deliveryID,
			Event:       eventType,
			PayloadJSON: string(payloadBytes),
		}); err != nil {
			if dedupeKey != "" {
				_, _ = s.db.Exec(ctx, `DELETE FROM webhook_sent_events WHERE webhook_id = ? AND dedupe_key = ?`, wh.ID, dedupeKey)
			}
			return fmt.Errorf("enqueue webhook delivery: %w", err)
		}
	}
	return nil
}

// Deliver performs one HTTP POST delivery, signing with HMAC-SHA256 when a
// secret is configured. Network failures, HTTP 429, and 5xx responses return
// model.TransientError so the job queue retries cleanly.
func (s *WebhookService) Deliver(ctx context.Context, p WebhookDeliverPayload) error {
	wh, secretEnc, err := scanWebhook(s.db.QueryRow(ctx, webhookSelectSQL+` WHERE id = ?`, p.WebhookID))
	if errors.Is(err, db.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load webhook %d for delivery: %w", p.WebhookID, err)
	}
	if !wh.Enabled && p.Event != WebhookEventTest {
		return nil
	}

	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, wh.URL, bytes.NewBufferString(p.PayloadJSON))
	if err != nil {
		return s.recordDeliveryFailure(ctx, wh.ID, 0, "invalid webhook url", false)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Edition-Webhook/1.0")
	req.Header.Set("X-Edition-Event", p.Event)
	req.Header.Set("X-Edition-Delivery", p.DeliveryID)

	if len(secretEnc) > 0 {
		secret, err := s.decryptSecret(ctx, secretEnc)
		if err != nil {
			return s.recordDeliveryFailure(ctx, wh.ID, 0, "failed to decrypt webhook secret", false)
		}
		req.Header.Set("X-Edition-Signature", "sha256="+SignWebhookPayload(secret, []byte(p.PayloadJSON)))
	}

	// Do not follow redirects on webhook POSTs so 301/302 never convert POST
	// to GET or forward X-Edition-Signature to another destination.
	clientCopy := *s.httpClient
	clientCopy.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	resp, err := clientCopy.Do(req)
	if err != nil {
		return s.recordDeliveryFailure(ctx, wh.ID, 0, "request failed", true)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		_, err := s.db.Exec(ctx, `
			UPDATE webhooks
			SET last_status = ?, last_error = NULL, last_delivered_at = ?, failure_count = 0, updated_at = ?
			WHERE id = ?`, resp.StatusCode, db.Now(), db.Now(), wh.ID)
		return err
	}
	transient := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= http.StatusInternalServerError
	return s.recordDeliveryFailure(ctx, wh.ID, resp.StatusCode, fmt.Sprintf("HTTP %d", resp.StatusCode), transient)
}

// SignWebhookPayload returns the hex-encoded HMAC-SHA256 signature of body.
func SignWebhookPayload(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *WebhookService) recordDeliveryFailure(ctx context.Context, id int64, status int, msg string, transient bool) error {
	var statusVal any
	if status > 0 {
		statusVal = status
	}
	_, _ = s.db.Exec(ctx, `
		UPDATE webhooks
		SET last_status = ?, last_error = ?, failure_count = failure_count + 1, updated_at = ?
		WHERE id = ?`, statusVal, msg, db.Now(), id)
	err := fmt.Errorf("webhook %d delivery failed: %s", id, msg)
	if transient {
		return &model.TransientError{Err: err}
	}
	return err
}

func (s *WebhookService) encryptSecret(ctx context.Context, secret string) ([]byte, error) {
	key, err := social.EnsureCredentialsKey(ctx, s.db)
	if err != nil {
		return nil, fmt.Errorf("load webhook encryption key: %w", err)
	}
	return social.EncryptJSON(key, struct {
		Secret string `json:"secret"`
	}{Secret: secret})
}

func (s *WebhookService) decryptSecret(ctx context.Context, blob []byte) (string, error) {
	key, err := social.EnsureCredentialsKey(ctx, s.db)
	if err != nil {
		return "", err
	}
	var payload struct {
		Secret string `json:"secret"`
	}
	if err := social.DecryptJSON(key, blob, &payload); err != nil {
		return "", err
	}
	return payload.Secret, nil
}

func (s *WebhookService) verifyTopic(ctx context.Context, topicID int64) error {
	var exists bool
	if err := s.db.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM topics WHERE id = ?)`, topicID).Scan(&exists); err != nil {
		return fmt.Errorf("check webhook topic_id: %w", err)
	}
	if !exists {
		return fmt.Errorf("%w: topic %d not found", ErrInvalidInput, topicID)
	}
	return nil
}

func newDeliveryID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
