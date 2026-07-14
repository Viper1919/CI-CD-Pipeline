package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
)

// maxBodyBytes caps how much of a request body we read. A push to a busy branch
// can carry a large payload, but the cap stops an unbounded/hostile body from
// exhausting memory. 5 MiB is comfortably above real GitHub push events.
const maxBodyBytes = 5 << 20

// Enqueuer is the slice of the store the webhook needs: turn an accepted push
// into a queued run. Depending on this narrow interface (rather than *store.Store)
// keeps the handler decoupled from Postgres and trivially testable with a fake.
type Enqueuer interface {
	// EnqueueRun records a queued run and returns its id and whether it was newly
	// created (false ⇒ a duplicate delivery we had already enqueued).
	EnqueueRun(ctx context.Context, source, repo, ref, commitSHA, deliveryID string) (runID int64, created bool, err error)
}

// server holds the webhook handler's dependencies: the shared secret used to
// verify signatures and the enqueuer runs are written to.
type server struct {
	secret   string
	enqueuer Enqueuer
}

// pushPayload is the consumer-side slice of GitHub's push event — only the
// fields we act on. encoding/json ignores everything else.
type pushPayload struct {
	Ref        string `json:"ref"`   // e.g. "refs/heads/main"
	After      string `json:"after"` // commit SHA the ref now points at
	Repository struct {
		FullName string `json:"full_name"` // "owner/repo"
	} `json:"repository"`
}

// handleWebhook is the single endpoint GitHub posts to. The order of checks is
// deliberate — cheap and security-critical rejections come before any parsing:
// method, then signature (on the raw body), then event type, then the payload.
func (s *server) handleWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Read the raw body once: the signature is computed over these exact bytes,
	// so we must verify before unmarshalling (and cannot re-read r.Body later).
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		http.Error(w, "cannot read body", http.StatusBadRequest)
		return
	}

	// Authenticate the request before trusting anything in it.
	if !verifySignature(s.secret, r.Header.Get("X-Hub-Signature-256"), body) {
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}

	// GitHub sends a one-off "ping" when a webhook is first configured, and many
	// event types we don't act on. Acknowledge them so GitHub sees success, but
	// only "push" enqueues a run.
	switch event := r.Header.Get("X-GitHub-Event"); event {
	case "push":
		// fall through to handling below
	case "ping":
		w.WriteHeader(http.StatusOK)
		return
	default:
		log.Printf("webhook: ignoring event %q", event)
		w.WriteHeader(http.StatusNoContent)
		return
	}

	// The delivery id is our idempotency key (see store.EnqueueRun); without it
	// we cannot dedupe at-least-once redeliveries, so require it.
	deliveryID := r.Header.Get("X-GitHub-Delivery")
	if deliveryID == "" {
		http.Error(w, "missing delivery id", http.StatusBadRequest)
		return
	}

	var payload pushPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}

	runID, created, err := s.enqueuer.EnqueueRun(
		r.Context(), "github",
		payload.Repository.FullName, payload.Ref, payload.After, deliveryID,
	)
	if err != nil {
		// A storage failure is ours, not the caller's. Return 500 so GitHub
		// retries the delivery later rather than dropping it.
		log.Printf("webhook: enqueue failed (delivery %s): %v", deliveryID, err)
		http.Error(w, "could not enqueue run", http.StatusInternalServerError)
		return
	}

	if created {
		log.Printf("webhook: queued run %d for %s %s (%.7s) delivery %s",
			runID, payload.Repository.FullName, payload.Ref, payload.After, deliveryID)
		w.WriteHeader(http.StatusAccepted)
	} else {
		// Duplicate delivery — already enqueued. Report success idempotently.
		log.Printf("webhook: duplicate delivery %s (run %d), ignoring", deliveryID, runID)
		w.WriteHeader(http.StatusOK)
	}
	fmt.Fprintf(w, "run %d\n", runID)
}
