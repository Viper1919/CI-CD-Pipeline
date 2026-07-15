package engine

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/Viper1919/CI-CD-Pipeline/store"
)

// terminalStatus is the single mapping from a run/step outcome to a stored
// status string, so it is worth pinning down every branch.
func TestTerminalStatus(t *testing.T) {
	cases := []struct {
		name     string
		exitCode int
		err      error
		want     string
	}{
		{"success", 0, nil, store.StatusPassed},
		{"nonzero exit", 7, nil, store.StatusFailed},
		{"cancelled", -1, context.Canceled, store.StatusCancelled},
		// A wrapped cancellation must still read as cancelled, not errored.
		{"wrapped cancel", -1, fmt.Errorf("waiting: %w", context.Canceled), store.StatusCancelled},
		{"infra error", -1, errors.New("docker unreachable"), store.StatusErrored},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := terminalStatus(tc.exitCode, tc.err); got != tc.want {
				t.Errorf("terminalStatus(%d, %v) = %q, want %q", tc.exitCode, tc.err, got, tc.want)
			}
		})
	}
}
