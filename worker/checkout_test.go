package main

import (
	"strings"
	"testing"

	"github.com/Viper1919/CI-CD-Pipeline/store"
)

func TestCheckoutStep_Public(t *testing.T) {
	step := checkoutStep(&store.ClaimedRun{Repo: "acme/app", CommitSHA: "abc123"}, "")

	if step.Name != "checkout" || step.Image != checkoutImage {
		t.Fatalf("bad step identity: %+v", step)
	}
	if len(step.Env) != 0 {
		t.Errorf("no token ⇒ no env, got %v", step.Env)
	}
	joined := strings.Join(step.Commands, "\n")
	if !strings.Contains(joined, `"https://github.com/acme/app.git" abc123`) {
		t.Errorf("fetch not pinned to plain URL + commit:\n%s", joined)
	}
}

func TestCheckoutStep_TokenTravelsAsEnvOnly(t *testing.T) {
	const token = "ghp_secret"
	step := checkoutStep(&store.ClaimedRun{Repo: "acme/app", CommitSHA: "abc123"}, token)

	if step.Env[checkoutTokenEnv] != token {
		t.Fatalf("token not in env: %v", step.Env)
	}
	joined := strings.Join(step.Commands, "\n")
	if strings.Contains(joined, token) {
		t.Errorf("token value leaked into command text (logged/persisted):\n%s", joined)
	}
	if !strings.Contains(joined, "$"+checkoutTokenEnv+"@github.com/acme/app.git") {
		t.Errorf("fetch URL should reference the token via the env variable:\n%s", joined)
	}
}

func TestWithCheckout_PrependsWithoutMutatingOriginal(t *testing.T) {
	spec := sampleSpec()
	run := sampleRun()

	got := withCheckout(spec, run, "")

	if len(got.Steps) != len(spec.Steps)+1 {
		t.Fatalf("want %d steps, got %d", len(spec.Steps)+1, len(got.Steps))
	}
	if got.Steps[0].Name != "checkout" {
		t.Errorf("first step should be the checkout, got %q", got.Steps[0].Name)
	}
	if got.Steps[1].Image != spec.Steps[0].Image {
		t.Errorf("user steps not preserved after the checkout: %+v", got.Steps)
	}
	if got.Name != spec.Name {
		t.Errorf("job name changed: %q -> %q", spec.Name, got.Name)
	}
	// The original — which is what gets persisted — must stay untouched.
	if len(spec.Steps) != 1 || spec.Steps[0].Name == "checkout" {
		t.Errorf("withCheckout mutated the resolved spec: %+v", spec.Steps)
	}
}
