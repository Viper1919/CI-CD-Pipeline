package main

import (
	"fmt"

	"github.com/Viper1919/CI-CD-Pipeline/engine"
	"github.com/Viper1919/CI-CD-Pipeline/store"
)

// checkoutImage is the image the implicit checkout step runs in. Pinned to an
// exact tag (not latest) so a run's behaviour doesn't change under our feet
// when the image publisher pushes something new. Its ENTRYPOINT is `git`, which
// is fine: the engine forces every step's entrypoint to `sh -c`, treating
// images as environments rather than applications.
const checkoutImage = "alpine/git:v2.54.0"

// checkoutTokenEnv is the container env variable the checkout step reads its
// GitHub token from. The token travels as environment — referenced from the
// command text as $CICD_CHECKOUT_TOKEN, never spliced into it — so it can't
// leak through step logs or a persisted spec.
const checkoutTokenEnv = "CICD_CHECKOUT_TOKEN"

// withCheckout returns a copy of spec with an implicit "checkout" step
// prepended, so the job's own steps find the repository tree waiting in
// /workspace at exactly the pushed commit. The spec stored on the run is the
// one the user authored; this expansion is a worker concern, applied only at
// execution time.
//
// The recorded steps therefore lead with a synthetic step 0 ("checkout",
// alpine/git) — deliberate: real CI systems surface checkout as a step, and its
// logs are where clone failures show up.
func withCheckout(spec *engine.JobSpec, run *store.ClaimedRun, token string) *engine.JobSpec {
	return &engine.JobSpec{
		Name:  spec.Name,
		Steps: append([]engine.Step{checkoutStep(run, token)}, spec.Steps...),
	}
}

// checkoutStep builds the synthetic step that populates the workspace with the
// repository tree at the run's commit.
//
// It fetches by URL (`git fetch <url>`) rather than configuring a remote, so
// the token-bearing URL is never written into .git/config — it exists only in
// the process environment and argv inside the checkout container. Fetching the
// exact commit SHA with --depth 1 gives the smallest download that still
// matches the code that triggered the run (GitHub permits fetching reachable
// SHAs directly), even if the branch has moved on since the push.
func checkoutStep(run *store.ClaimedRun, token string) engine.Step {
	fetchURL := "https://github.com/" + run.Repo + ".git"
	var env map[string]string
	if token != "" {
		// x-access-token is GitHub's conventional basic-auth username for token
		// auth over HTTPS; the shell expands the variable inside the container.
		fetchURL = fmt.Sprintf("https://x-access-token:$%s@github.com/%s.git", checkoutTokenEnv, run.Repo)
		env = map[string]string{checkoutTokenEnv: token}
	}
	return engine.Step{
		Name:  "checkout",
		Image: checkoutImage,
		Env:   env,
		Commands: []string{
			"git init -q .",
			fmt.Sprintf(`git fetch -q --depth 1 "%s" %s`, fetchURL, run.CommitSHA),
			"git checkout -q --detach FETCH_HEAD",
		},
	}
}
