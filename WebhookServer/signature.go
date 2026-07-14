package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// GitHub signs each webhook with HMAC-SHA256 of the raw request body, keyed by
// the shared secret, and sends it in the X-Hub-Signature-256 header as
// "sha256=<hex digest>". Verifying it is what proves a request genuinely came
// from GitHub and was not tampered with — without it, anyone who knows the URL
// could trigger runs.
const signaturePrefix = "sha256="

// verifySignature reports whether header (the X-Hub-Signature-256 value) is a
// valid signature of body under secret.
//
// The comparison uses hmac.Equal, which is constant-time: it does not return
// early on the first differing byte, so an attacker cannot learn the correct
// signature by timing how long a guess takes to be rejected.
func verifySignature(secret, header string, body []byte) bool {
	if !strings.HasPrefix(header, signaturePrefix) {
		return false
	}
	return hmac.Equal([]byte(header), []byte(computeSignature(secret, body)))
}

// computeSignature returns the expected X-Hub-Signature-256 value for body.
func computeSignature(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return signaturePrefix + hex.EncodeToString(mac.Sum(nil))
}
