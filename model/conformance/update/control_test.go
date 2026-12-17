package conformance

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/temporalio/umpire/hosts/go/model"
	"temporal.local/umpire/update/update/harness"
)

func witnessSteps(t testing.TB, name string) []model.Entry {
	t.Helper()
	for _, w := range witnesses() {
		if w.name == name {
			return w.steps
		}
	}
	t.Fatalf("no witness %s", name)
	return nil
}

// TestControl seeds one defect into the shim and requires the judge to leave its effect
// unexplained at the named step of a witness that the healthy shim passes. The server package is
// never modified: each defect is the shim doing what the package's callers must not.
func TestControl(t *testing.T) {
	for _, c := range []struct {
		name    string
		faults  faults
		witness string
		at      int // the index of the step that must be unexplained
	}{
		// PROOF's first target bug: the persistence-error path, where the handler applies the
		// buffer of a transaction that did not persist, after Clear.
		{"cleared-commit", faults{clearedCommit: true},
			"a_persistence_error_leaves_the_aborted_acceptance_detached_in_sent", 7},
		// PROOF's second target bug: callbacks settle in reverse registration order.
		{"reverse-apply", faults{reverseApply: true},
			"accept_and_respond_commit_in_registration_order", 4},
		// The task's own control: a commit that cancels the buffer.
		{"commit-cancels", faults{commitCancels: true},
			"accept_and_respond_commit_in_registration_order", 4},
	} {
		t.Run(c.name, func(t *testing.T) {
			steps := witnessSteps(t, c.witness)
			trace := harness.NewTrace(emptyWorld(t), startState(), steps...)
			s := &subject{d: driver{faults: c.faults}}

			res, err := harness.Drive(t.Context(), s, trace)
			require.NoError(t, err)
			require.NotNil(t, res.LastResponse.GetUnexplained(), "the seeded defect must be unexplained")
			require.Equal(t, c.at, res.FailedStep)
			require.Equal(t, c.at+1, res.StepsExecuted, "the run stops at the first unexplained step")

			// The same trace on the healthy shim is explained: the defect alone changes the verdict.
			harness.Run(t, &subject{}, trace)
		})
	}
}
