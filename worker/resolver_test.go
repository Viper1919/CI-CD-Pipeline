package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Viper1919/CI-CD-Pipeline/store"
)

// newResolver points a gitHubResolver at a test server instead of real GitHub.
func newResolver(baseURL, token string) *gitHubResolver {
	r := newGitHubResolver(token)
	r.apiBase = baseURL
	return r
}

func TestResolve_FetchesSpecAtCommit(t *testing.T) {
	const specBody = `{"name":"ci","steps":[{"image":"alpine:3.20","commands":["echo hi"]}]}`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The request must target the file at the exact commit, authenticated.
		if got := r.URL.Path; got != "/repos/acme/app/contents/"+specFileName {
			t.Errorf("path = %q", got)
		}
		if got := r.URL.Query().Get("ref"); got != "abc123" {
			t.Errorf("ref = %q, want abc123", got)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer tok" {
			t.Errorf("auth header = %q", got)
		}
		w.Write([]byte(specBody))
	}))
	defer srv.Close()

	spec, err := newResolver(srv.URL, "tok").Resolve(context.Background(),
		&store.ClaimedRun{Source: "github", Repo: "acme/app", CommitSHA: "abc123"})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if len(spec.Steps) != 1 || spec.Steps[0].Image != "alpine:3.20" {
		t.Fatalf("bad spec parse: %+v", spec)
	}
}

func TestResolve_MissingSpecIsError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "Not Found", http.StatusNotFound)
	}))
	defer srv.Close()

	_, err := newResolver(srv.URL, "").Resolve(context.Background(),
		&store.ClaimedRun{Source: "github", Repo: "acme/app", CommitSHA: "abc123"})
	if err == nil || !strings.Contains(err.Error(), specFileName) {
		t.Fatalf("expected a not-found error mentioning %s, got %v", specFileName, err)
	}
}

func TestResolve_RejectsUnknownSource(t *testing.T) {
	_, err := newGitHubResolver("").Resolve(context.Background(),
		&store.ClaimedRun{Source: "gitlab", Repo: "acme/app", CommitSHA: "abc123"})
	if err == nil {
		t.Fatal("expected an unsupported-source error")
	}
}
