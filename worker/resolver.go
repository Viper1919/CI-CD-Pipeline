package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/Viper1919/CI-CD-Pipeline/engine"
	"github.com/Viper1919/CI-CD-Pipeline/store"
)

// specFileName is the pipeline definition the worker looks for at the repo root.
// A single fixed name keeps the contract simple; it can grow into a search list
// (.cicd.yaml, .cicd/…) later if needed.
const specFileName = ".cicd.json"

// defaultGitHubAPI is GitHub's REST base. Overridable on the resolver so tests
// can point it at an httptest server.
const defaultGitHubAPI = "https://api.github.com"

// maxSpecBytes caps how much of a response we read — a pipeline spec is small,
// so anything larger is a misconfiguration or a hostile response, not a spec.
const maxSpecBytes = 1 << 20

// gitHubResolver fetches specFileName from a repository at an exact commit using
// GitHub's contents API. Fetching the single file (rather than cloning the repo)
// is enough to *resolve* the spec; checking the source tree out into the
// workspace is a separate, later concern — see the note in main.go.
type gitHubResolver struct {
	apiBase string
	token   string // optional; required only for private repositories
	client  *http.Client
}

// newGitHubResolver builds a resolver. token may be empty for public repos; when
// set it authenticates the contents request so private repos resolve too.
func newGitHubResolver(token string) *gitHubResolver {
	return &gitHubResolver{
		apiBase: defaultGitHubAPI,
		token:   token,
		client:  &http.Client{Timeout: 15 * time.Second},
	}
}

// Resolve fetches and parses the run's spec at its commit. It pins the fetch to
// the exact commit SHA (not the branch ref) so the spec matches the code that
// triggered the run, even if the branch has moved on since the push.
func (g *gitHubResolver) Resolve(ctx context.Context, run *store.ClaimedRun) (*engine.JobSpec, error) {
	if run.Source != "github" {
		return nil, fmt.Errorf("unsupported run source %q", run.Source)
	}

	// GET /repos/{owner/repo}/contents/{path}?ref={sha}. The raw media type makes
	// the response body the file's bytes directly, rather than base64-in-JSON.
	endpoint := fmt.Sprintf("%s/repos/%s/contents/%s?ref=%s",
		g.apiBase, run.Repo, specFileName, url.QueryEscape(run.CommitSHA))

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("building spec request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github.raw+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if g.token != "" {
		req.Header.Set("Authorization", "Bearer "+g.token)
	}

	resp, err := g.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetching %s: %w", specFileName, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSpecBytes))
	if err != nil {
		return nil, fmt.Errorf("reading spec response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		// A 404 here usually means the repo has no pipeline file at that commit —
		// worth surfacing plainly, since it is the most common "why didn't my run
		// work" cause.
		return nil, fmt.Errorf("fetching %s from %s@%.7s: %s",
			specFileName, run.Repo, run.CommitSHA, resp.Status)
	}

	return engine.ParseJobSpec(body)
}
