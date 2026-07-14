package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const testSecret = "s3cr3t"

// fakeEnqueuer stands in for the store so the handler can be tested without
// Postgres. It records calls and can simulate a duplicate delivery.
type fakeEnqueuer struct {
	calls     int
	lastRepo  string
	lastSHA   string
	created   bool // value returned as the "created" flag
	returnErr error
}

func (f *fakeEnqueuer) EnqueueRun(_ context.Context, _, repo, _, commitSHA, _ string) (int64, bool, error) {
	f.calls++
	f.lastRepo, f.lastSHA = repo, commitSHA
	return 42, f.created, f.returnErr
}

// newRequest builds a signed push request, so tests exercise the real signature
// path rather than bypassing it.
func newRequest(event string, body string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/webhook", strings.NewReader(body))
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-GitHub-Delivery", "delivery-123")
	req.Header.Set("X-Hub-Signature-256", computeSignature(testSecret, []byte(body)))
	return req
}

func TestVerifySignature(t *testing.T) {
	body := []byte(`{"hello":"world"}`)
	good := computeSignature(testSecret, body)

	if !verifySignature(testSecret, good, body) {
		t.Error("valid signature rejected")
	}
	if verifySignature(testSecret, good, []byte("tampered")) {
		t.Error("signature accepted for a different body")
	}
	if verifySignature("wrong-secret", good, body) {
		t.Error("signature accepted under the wrong secret")
	}
	if verifySignature(testSecret, "not-prefixed", body) {
		t.Error("signature without sha256= prefix accepted")
	}
}

func TestHandleWebhook_ValidPushEnqueues(t *testing.T) {
	fake := &fakeEnqueuer{created: true}
	srv := &server{secret: testSecret, enqueuer: fake}

	body := `{"ref":"refs/heads/main","after":"abc123","repository":{"full_name":"acme/app"}}`
	rec := httptest.NewRecorder()
	srv.handleWebhook(rec, newRequest("push", body))

	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusAccepted)
	}
	if fake.calls != 1 {
		t.Fatalf("enqueue called %d times, want 1", fake.calls)
	}
	if fake.lastRepo != "acme/app" || fake.lastSHA != "abc123" {
		t.Errorf("enqueued repo=%q sha=%q, want acme/app / abc123", fake.lastRepo, fake.lastSHA)
	}
}

func TestHandleWebhook_DuplicateIsIdempotent(t *testing.T) {
	fake := &fakeEnqueuer{created: false} // store reports "already enqueued"
	srv := &server{secret: testSecret, enqueuer: fake}

	body := `{"ref":"refs/heads/main","after":"abc123","repository":{"full_name":"acme/app"}}`
	rec := httptest.NewRecorder()
	srv.handleWebhook(rec, newRequest("push", body))

	// A duplicate is a success (200), not an error — GitHub must not keep retrying.
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
}

func TestHandleWebhook_BadSignatureRejected(t *testing.T) {
	fake := &fakeEnqueuer{}
	srv := &server{secret: testSecret, enqueuer: fake}

	req := newRequest("push", `{"ref":"refs/heads/main"}`)
	req.Header.Set("X-Hub-Signature-256", "sha256=deadbeef") // wrong signature
	rec := httptest.NewRecorder()
	srv.handleWebhook(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
	}
	if fake.calls != 0 {
		t.Error("enqueued despite an invalid signature")
	}
}

func TestHandleWebhook_PingAcknowledgedNotEnqueued(t *testing.T) {
	fake := &fakeEnqueuer{}
	srv := &server{secret: testSecret, enqueuer: fake}

	rec := httptest.NewRecorder()
	srv.handleWebhook(rec, newRequest("ping", `{"zen":"Keep it simple"}`))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if fake.calls != 0 {
		t.Error("ping should not enqueue a run")
	}
}

func TestHandleWebhook_MissingDeliveryIDRejected(t *testing.T) {
	fake := &fakeEnqueuer{}
	srv := &server{secret: testSecret, enqueuer: fake}

	body := `{"ref":"refs/heads/main","after":"abc","repository":{"full_name":"acme/app"}}`
	req := newRequest("push", body)
	req.Header.Del("X-GitHub-Delivery") // no idempotency key
	rec := httptest.NewRecorder()
	srv.handleWebhook(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
	}
	if fake.calls != 0 {
		t.Error("should not enqueue without a delivery id")
	}
}
