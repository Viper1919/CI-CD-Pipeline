package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Viper1919/CI-CD-Pipeline/store"
)

// fakeReader serves canned data and records the limit it was asked for.
type fakeReader struct {
	runs     []store.RunSummary
	run      *store.RunDetail
	steps    []store.StepRecord
	err      error
	gotLimit int
}

func (f *fakeReader) ListRuns(_ context.Context, limit int) ([]store.RunSummary, error) {
	f.gotLimit = limit
	return f.runs, f.err
}

func (f *fakeReader) GetRun(context.Context, int64) (*store.RunDetail, error) {
	if f.run == nil && f.err == nil {
		return nil, store.ErrRunNotFound
	}
	return f.run, f.err
}

func (f *fakeReader) ListSteps(context.Context, int64) ([]store.StepRecord, error) {
	return f.steps, nil
}

func serve(t *testing.T, f *fakeReader, url string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	(&server{reader: f}).routes().ServeHTTP(rec, httptest.NewRequest("GET", url, nil))
	return rec
}

func TestListRuns(t *testing.T) {
	f := &fakeReader{runs: []store.RunSummary{{ID: 2, Status: store.StatusPassed}, {ID: 1, Status: store.StatusFailed}}}
	rec := serve(t, f, "/api/runs")

	if rec.Code != 200 {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body)
	}
	if f.gotLimit != defaultRunLimit {
		t.Errorf("default limit not applied: got %d", f.gotLimit)
	}
	var body struct {
		Runs []store.RunSummary `json:"runs"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Runs) != 2 || body.Runs[0].ID != 2 {
		t.Errorf("bad payload: %+v", body.Runs)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Errorf("CORS header missing, got %q", got)
	}
}

func TestListRuns_LimitParam(t *testing.T) {
	f := &fakeReader{}
	serve(t, f, "/api/runs?limit=10")
	if f.gotLimit != 10 {
		t.Errorf("limit not passed through: got %d", f.gotLimit)
	}

	// Over the cap ⇒ clamped, not rejected.
	serve(t, f, "/api/runs?limit=99999")
	if f.gotLimit != maxRunLimit {
		t.Errorf("limit not capped: got %d", f.gotLimit)
	}

	if rec := serve(t, f, "/api/runs?limit=bogus"); rec.Code != 400 {
		t.Errorf("bogus limit: status %d, want 400", rec.Code)
	}
	if rec := serve(t, f, "/api/runs?limit=-1"); rec.Code != 400 {
		t.Errorf("negative limit: status %d, want 400", rec.Code)
	}
}

func TestGetRun(t *testing.T) {
	f := &fakeReader{
		run:   &store.RunDetail{RunSummary: store.RunSummary{ID: 7, Status: store.StatusPassed}},
		steps: []store.StepRecord{{Idx: 0, Name: "checkout", Logs: "cloning..."}},
	}
	rec := serve(t, f, "/api/runs/7")

	if rec.Code != 200 {
		t.Fatalf("status %d, body %s", rec.Code, rec.Body)
	}
	var body struct {
		Run   store.RunDetail    `json:"run"`
		Steps []store.StepRecord `json:"steps"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Run.ID != 7 || len(body.Steps) != 1 || body.Steps[0].Logs != "cloning..." {
		t.Errorf("bad payload: %+v", body)
	}
}

func TestGetRun_NotFoundAndBadID(t *testing.T) {
	if rec := serve(t, &fakeReader{}, "/api/runs/99"); rec.Code != 404 {
		t.Errorf("missing run: status %d, want 404", rec.Code)
	}
	if rec := serve(t, &fakeReader{}, "/api/runs/xyz"); rec.Code != 400 {
		t.Errorf("non-integer id: status %d, want 400", rec.Code)
	}
}

func TestInternalErrorHidesCause(t *testing.T) {
	rec := serve(t, &fakeReader{err: errors.New("pg: connection refused to db-host")}, "/api/runs")
	if rec.Code != 500 {
		t.Fatalf("status %d, want 500", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "db-host") {
		t.Errorf("database error leaked to the client: %s", rec.Body)
	}
}
