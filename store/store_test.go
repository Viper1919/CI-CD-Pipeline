package store

import "testing"

// nullableExit decides whether an exit code is stored or written as SQL NULL.
// Only passed/failed runs carry a meaningful exit code; everything else must be
// NULL rather than a misleading 0 or -1.
func TestNullableExit(t *testing.T) {
	if got := nullableExit(StatusPassed, 0); got == nil || *got != 0 {
		t.Errorf("passed: got %v, want pointer to 0", got)
	}
	if got := nullableExit(StatusFailed, 7); got == nil || *got != 7 {
		t.Errorf("failed: got %v, want pointer to 7", got)
	}
	for _, status := range []string{StatusCancelled, StatusErrored, StatusSkipped, StatusRunning} {
		if got := nullableExit(status, -1); got != nil {
			t.Errorf("%s: got %v, want nil (NULL)", status, got)
		}
	}
}
