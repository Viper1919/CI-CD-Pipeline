package main

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
)

// WebhookPayload is the *consumer* side of this project's schema story: the shape
// is defined by GitHub/GitLab, and we only pick out the fields we care about.
// Unlisted fields in the incoming JSON are simply ignored by encoding/json.
type WebhookPayload struct {
	Ref    string `json:"ref"`
	Before string `json:"before"`
	After  string `json:"after"`

	Repository struct {
		Name string `json:"name"`
	} `json:"repository"`
}

func main() {
	// Minimal HTTP server exposing a single webhook endpoint. This is an early
	// scaffold — signature verification (X-Hub-Signature-256) and run enqueueing
	// come later (see CLAUDE.md → Next Steps).
	http.HandleFunc("/webhook", webhookHandler)
	log.Fatal(http.ListenAndServe(":8080", nil))
}

// webhookHandler accepts a push event and (for now) decodes and logs it.
func webhookHandler(writer http.ResponseWriter, request *http.Request) {
	// Only POST carries a webhook body; reject anything else and stop. The
	// missing `return` here previously let non-POST requests fall through and
	// try to decode an empty/foreign body.
	if request.Method != http.MethodPost {
		writer.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	body, err := io.ReadAll(request.Body)
	if err != nil {
		writer.WriteHeader(http.StatusInternalServerError)
		return
	}

	var payload WebhookPayload
	// Previously referenced an undefined `w` here — a straight compile error.
	if err := json.Unmarshal(body, &payload); err != nil {
		writer.WriteHeader(http.StatusBadRequest)
		return
	}

	log.Printf("webhook: repo=%q ref=%q %s..%s",
		payload.Repository.Name, payload.Ref, payload.Before, payload.After)

	writer.WriteHeader(http.StatusOK)
}
