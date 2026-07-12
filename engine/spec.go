package engine

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// Step is a single stage of a job: one container, running one image, executing
// an ordered list of shell command lines. A job is a sequence of Steps that all
// share a workspace volume (see runner.go), so a later step can consume files a
// earlier step produced — even when the two steps use different images.
type Step struct {
	// Name is a human label for the step ("build", "test", ...). Optional; when
	// empty the runner falls back to a positional label ("step-1"). It exists so
	// logs — and later the persistence layer and UI — can refer to steps by name.
	Name string `json:"name"`

	// Image is the container image reference to run for this step,
	// e.g. "golang:1.22-alpine". Required.
	Image string `json:"image"`

	// User optionally overrides the image's default user, in Docker's
	// "user[:group]" form (name or UID). Empty means "use the image default"
	// (usually root). Documented security tradeoff — see CLAUDE.md.
	User string `json:"user"`

	// Env optionally sets environment variables inside the step's container, as
	// a name → value map. This is how a caller passes configuration — and
	// secrets, like the worker's checkout token — to a step without baking it
	// into the command text (which is logged and persisted; the environment is
	// not). Values are visible to every command in the step.
	Env map[string]string `json:"env"`

	// Commands is the ordered list of shell command lines to execute. They are
	// joined into a single script and handed to `sh -c` inside the container,
	// so the step's image MUST contain `sh` (rules out scratch/distroless).
	Commands []string `json:"commands"`
}

// JobSpec is the user-facing schema — the contract this project exposes to
// people who want to run CI jobs.
//
// This is the "author" side of the runner's translation boundary: the runner's
// job is to translate a JobSpec into the Docker Engine API. Keeping this struct
// backend-agnostic (nothing here mentions Docker) is what will later let us swap
// Docker for Kubernetes pods by rewriting only the translator, not this schema.
//
// v2 introduced multi-step jobs: a job is now a list of Steps rather than a
// single image+commands. The flat v1 form is still accepted for backward
// compatibility — see UnmarshalJSON.
type JobSpec struct {
	// Name is an optional label for the whole job. Surfaced in logs and reserved
	// for the coming persistence layer / UI vocabulary.
	Name string `json:"name"`

	// Steps are executed in order, each in its own container, all sharing one
	// workspace volume. Required (at least one).
	Steps []Step `json:"steps"`
}

// UnmarshalJSON accepts two shapes so the schema could evolve to multi-step
// without breaking every spec written against v1:
//
//	v2 (canonical):  {"name": "...", "steps": [{"image": ..., "commands": [...]}, ...]}
//	v1 (shorthand):  {"image": ..., "user": ..., "commands": [...]}
//
// The v1 flat form is treated as a job with exactly one step. We disambiguate on
// the presence of the "steps" key: if it is present we parse strictly as v2, and
// mixing the two forms (a top-level "image" alongside "steps") is rejected as an
// unknown field rather than silently ignored.
//
// Strictness is enforced here, inside UnmarshalJSON, because the outer decoder's
// DisallowUnknownFields does not propagate through a custom unmarshaller — once
// we take over decoding, catching typos is our responsibility.
func (s *JobSpec) UnmarshalJSON(data []byte) error {
	// Probe only for the discriminator key. json.RawMessage is non-nil whenever
	// "steps" appears at all (even as null), which is exactly the signal we want.
	var probe struct {
		Steps json.RawMessage `json:"steps"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return err
	}

	if probe.Steps != nil {
		// Canonical v2 form. Decode strictly into a twin type (not *JobSpec, or we
		// would recurse into this method forever).
		var v2 struct {
			Name  string `json:"name"`
			Steps []Step `json:"steps"`
		}
		if err := strictUnmarshal(data, &v2); err != nil {
			return err
		}
		s.Name = v2.Name
		s.Steps = v2.Steps
		return nil
	}

	// Backward-compatible v1 flat form: one implicit step.
	var v1 struct {
		Name     string   `json:"name"`
		Image    string   `json:"image"`
		User     string   `json:"user"`
		Commands []string `json:"commands"`
	}
	if err := strictUnmarshal(data, &v1); err != nil {
		return err
	}
	s.Name = v1.Name
	s.Steps = []Step{{
		Name:     v1.Name,
		Image:    v1.Image,
		User:     v1.User,
		Commands: v1.Commands,
	}}
	return nil
}

// strictUnmarshal decodes JSON into v while rejecting unknown fields, so a typo
// in a spec key fails loudly instead of being silently dropped. DisallowUnknownFields
// applies recursively, so step-level typos are caught too.
func strictUnmarshal(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// LoadJobSpec reads and parses a JobSpec from a JSON file on disk (the CLI's
// input). It is thin I/O over ParseJobSpec, which owns the actual decode.
func LoadJobSpec(path string) (*JobSpec, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("opening job spec %q: %w", path, err)
	}
	spec, err := ParseJobSpec(data)
	if err != nil {
		return nil, fmt.Errorf("job spec %q: %w", path, err)
	}
	return spec, nil
}

// ParseJobSpec parses and validates a JobSpec from raw JSON bytes. It is the
// in-memory counterpart to LoadJobSpec, for callers that already hold the spec
// as bytes — chiefly the worker, which resolves a spec from a repository over
// the network rather than from a file. The strict, form-detecting decode lives
// in JobSpec.UnmarshalJSON; this handles decode framing and validation.
func ParseJobSpec(data []byte) (*JobSpec, error) {
	var spec JobSpec
	if err := json.Unmarshal(data, &spec); err != nil {
		return nil, fmt.Errorf("parsing job spec: %w", err)
	}
	if err := spec.validate(); err != nil {
		return nil, err
	}
	return &spec, nil
}

// validate enforces the minimum a spec needs to be runnable. We check up front,
// before touching Docker, so failures are cheap and the error points at the
// spec rather than surfacing as an obscure Engine API error later.
func (s *JobSpec) validate() error {
	if len(s.Steps) == 0 {
		return fmt.Errorf("job spec: must contain at least one step")
	}
	for i, step := range s.Steps {
		if step.Image == "" {
			return fmt.Errorf("job spec: step %d (%q): \"image\" is required", i+1, step.Name)
		}
		if len(step.Commands) == 0 {
			return fmt.Errorf("job spec: step %d (%q): \"commands\" must contain at least one command", i+1, step.Name)
		}
		for name := range step.Env {
			// "=" would silently split into a different variable when rendered as
			// Docker's NAME=value form; an empty name is meaningless. Reject both
			// here so the error names the spec, not a container start failure.
			if name == "" || strings.Contains(name, "=") {
				return fmt.Errorf("job spec: step %d (%q): invalid env variable name %q", i+1, step.Name, name)
			}
		}
	}
	return nil
}
