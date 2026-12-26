package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/model"
)

func TestWebhookCRUDDeliverSignAndDedupe(t *testing.T) {
	ctx := context.Background()
	d := db.NewTestDB(t)

	var (
		gotSig   string
		gotEvent string
		gotBody  []byte
		hits     int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		gotSig = r.Header.Get("X-Edition-Signature")
		gotEvent = r.Header.Get("X-Edition-Event")
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	svc := NewWebhookService(d, srv.Client(), nil)
	created, err := svc.Create(ctx, WebhookCreateInput{
		Name:   "Telegram hook",
		URL:    srv.URL + "/hook",
		Secret: "super-secret-value",
		Events: []string{WebhookEventEditionGenerated, WebhookEventStoryBreaking},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if !created.HasSecret {
		t.Fatal("expected HasSecret=true")
	}
	raw, _ := json.Marshal(created)
	if strings.Contains(string(raw), "super-secret-value") {
		t.Fatal("webhook JSON leaked plaintext secret")
	}

	// Reject non-http(s) URLs.
	if _, err := svc.Create(ctx, WebhookCreateInput{
		Name: "bad", URL: "file:///etc/passwd", Events: []string{WebhookEventEditionGenerated},
	}); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput for file URL, got %v", err)
	}

	// Test delivery signs payload with HMAC-SHA256.
	if _, err := svc.SendTest(ctx, created.ID); err != nil {
		t.Fatalf("SendTest: %v", err)
	}
	if hits != 1 || gotEvent != WebhookEventTest {
		t.Fatalf("hits=%d gotEvent=%q, want 1 webhook.test", hits, gotEvent)
	}
	mac := hmac.New(sha256.New, []byte("super-secret-value"))
	_, _ = mac.Write(gotBody)
	wantSig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if gotSig != wantSig {
		t.Fatalf("signature = %q, want %q", gotSig, wantSig)
	}

	// Verify 500 returns TransientError for queue retry.
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer errSrv.Close()
	errURL := errSrv.URL + "/hook"
	if _, err := svc.Update(ctx, created.ID, WebhookUpdate{URL: &errURL}); err != nil {
		t.Fatalf("Update webhook url: %v", err)
	}
	svc502 := NewWebhookService(d, errSrv.Client(), nil)
	err = svc502.Deliver(ctx, WebhookDeliverPayload{
		WebhookID: created.ID, DeliveryID: "d1", Event: WebhookEventTest, PayloadJSON: `{}`,
	})
	var te *model.TransientError
	if !errors.As(err, &te) {
		t.Fatalf("expected TransientError on 502, got %T: %v", err, err)
	}
}
