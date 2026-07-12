package engine

import (
	"os"
	"path/filepath"
	"testing"
)

func writeSpec(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "spec.json")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestV2MultiStep(t *testing.T) {
	s, err := LoadJobSpec(writeSpec(t, `{"name":"j","steps":[
		{"name":"build","image":"alpine:3.20","commands":["echo hi"]},
		{"image":"busybox","commands":["cat x"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Steps) != 2 || s.Steps[0].Image != "alpine:3.20" || s.Steps[1].Image != "busybox" {
		t.Fatalf("bad parse: %+v", s)
	}
}

func TestV1FlatBackwardCompat(t *testing.T) {
	s, err := LoadJobSpec(writeSpec(t, `{"image":"alpine:3.20","user":"","commands":["echo hi","uname -a"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Steps) != 1 || s.Steps[0].Image != "alpine:3.20" || len(s.Steps[0].Commands) != 2 {
		t.Fatalf("v1 flat form should become one step: %+v", s)
	}
}

func TestStepEnv(t *testing.T) {
	s, err := LoadJobSpec(writeSpec(t, `{"steps":[
		{"image":"alpine:3.20","env":{"FOO":"bar","TOKEN":"s3cret"},"commands":["echo $FOO"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if s.Steps[0].Env["FOO"] != "bar" || s.Steps[0].Env["TOKEN"] != "s3cret" {
		t.Fatalf("env not parsed: %+v", s.Steps[0].Env)
	}

	// Names that would corrupt Docker's NAME=value rendering are rejected.
	if _, err := LoadJobSpec(writeSpec(t, `{"steps":[{"image":"a","env":{"A=B":"x"},"commands":["x"]}]}`)); err == nil {
		t.Fatal("expected rejection of env name containing '='")
	}
	if _, err := LoadJobSpec(writeSpec(t, `{"steps":[{"image":"a","env":{"":"x"},"commands":["x"]}]}`)); err == nil {
		t.Fatal("expected rejection of empty env name")
	}
}

func TestBuildEnvSortedRendering(t *testing.T) {
	got := buildEnv(map[string]string{"B": "2", "A": "1"})
	if len(got) != 2 || got[0] != "A=1" || got[1] != "B=2" {
		t.Fatalf("buildEnv = %v, want [A=1 B=2]", got)
	}
	if buildEnv(nil) != nil {
		t.Fatal("buildEnv(nil) should be nil")
	}
}

func TestStrictRejectsUnknownAndEmpty(t *testing.T) {
	if _, err := LoadJobSpec(writeSpec(t, `{"steps":[{"image":"a","commands":["x"],"typo":1}]}`)); err == nil {
		t.Fatal("expected unknown-field rejection")
	}
	if _, err := LoadJobSpec(writeSpec(t, `{"steps":[]}`)); err == nil {
		t.Fatal("expected at-least-one-step rejection")
	}
	if _, err := LoadJobSpec(writeSpec(t, `{"steps":[{"commands":["x"]}]}`)); err == nil {
		t.Fatal("expected missing-image rejection")
	}
}
