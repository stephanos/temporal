package conformance

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/temporalio/umpire/hosts/go/model"
	intent "temporal.local/umpire/updateintent/updateintent"
	iharness "temporal.local/umpire/updateintent/updateintent/harness"
)

// The Update Model of update_intent.py adds four claims of intended behaviour that the server's
// behaviour refutes. `umpire check explore native --record-out` writes each refutation as a judged
// record (under the ignored gen/, never committed); ReproduceRecord drives the unmodified package along it and
// passes if and only if the package refutes the same claim at the record's last step. The records
// are read by a Subject over the variant's generated package, a second adapter over the same driver.

// ReviewedIntentIRHash is the IRHash of the variant this adapter was reviewed against.
const ReviewedIntentIRHash = "45d16c9316c55f207afa5a6659b63e58bcb93455844b7d1db608007b6c5672e4"

func TestIntentGuard(t *testing.T) {
	require.Equal(t, ReviewedIntentIRHash, intent.IRHash,
		"the intent Model changed: review the adapter, then update ReviewedIntentIRHash")
}

// recordsDir is where the refutations were recorded: the make target names a fresh directory, and
// the README's command uses gen/records.
func recordsDir() string {
	if dir := os.Getenv("UMPIRE_UPDATE_RECORDS"); dir != "" {
		return dir
	}
	return "gen/records"
}

func intentCase(t *testing.T, claim string, steps int) {
	t.Helper()
	res := iharness.ReproduceRecord(t, &intentSubject{}, filepath.Join(recordsDir(), claim+".txtpb"))
	require.Equal(t, steps, res.StepsExecuted, "the record is the checker's shortest counterexample")
}

// The server's defect: a waiter hangs. The worker closes the workflow and sends a trailing
// Acceptance for an Update it was sent (the handler processes messages that have no
// PROTOCOL_MESSAGE command after the commands, workflow_task_completed_handler.go:203-211, and a
// closed store aborts instead, update.go:533), the buffer holds a provisional abort, and a
// persistence error then clears the registry before effects.Cancel (context.go:174 from :898,
// then respondworkflowtaskcompleted/api.go:702). Clear skips the provisionally aborted Update
// (abort_reason.go:48) and drops the map, and Cancel restores Sent (update.go:308-312) without
// settling either future. This is the production case.
func TestFindingNoDeliveredWaiterLeftBehind(t *testing.T) {
	intentCase(t, "no_delivered_waiter_left_behind", 6)
}

// The same defect for an Update that was never sent, which the checker finds one step sooner:
// the rollback restores Admitted, so it omits the delivery that production has.
func TestFindingNoWaiterLeftBehind(t *testing.T) {
	intentCase(t, "no_waiter_left_behind", 5)
}

// Observation for the owner, not a defect: an aborted Update stays in the registry until Clear,
// because registry.go:86-87 excludes only completed and rejected Updates.
func TestObservationAbortedLeavesRegistry(t *testing.T) {
	intentCase(t, "aborted_leaves_registry", 2)
}

// Observation for the owner, not a defect: a rejection reads as COMPLETED with the rejection
// failure, because the API's lifecycle enum has no REJECTED stage.
func TestObservationRejectionReportedDistinctly(t *testing.T) {
	intentCase(t, "rejection_reported_distinctly", 3)
}

// The variant's enums by member name.
var (
	intentPhases     = enumValues[intent.Phase, intent.PhaseOrder]()
	intentCalls      = enumValues[intent.Call, intent.CallOrder]()
	intentOutcomes   = enumValues[intent.OutcomeKind, intent.OutcomeKindOrder]()
	intentErrorKinds = enumValues[intent.ErrorKind, intent.ErrorKindOrder]()
	intentReasons    = enumValues[intent.AbortReason, intent.AbortReasonOrder]()
)

func intentReasonName(r intent.AbortReason) string {
	for name, v := range intentReasons {
		if v == r {
			return name
		}
	}
	panic(fmt.Sprintf("the Model has no abort reason %d", r))
}

// intentSubject is the Subject over the variant's generated package.
type intentSubject struct{ d driver }

var _ iharness.Subject = (*intentSubject)(nil)

func (s *intentSubject) Reset(ctx context.Context, _ intent.World, start intent.State) error {
	s.d.reset(ctx)
	reset, err := s.Observe(ctx)
	if err != nil {
		return err
	}
	if reset.Compare(start) != 0 {
		return fmt.Errorf("the subject starts only from %s, not %s", reset, start)
	}
	return nil
}

func (s *intentSubject) CallerAdmit(ctx context.Context, immediate bool) (iharness.StepResult, error) {
	return toIntentResult(s.d.admit(ctx, immediate))
}

func (s *intentSubject) HistorySend(ctx context.Context) (iharness.StepResult, error) {
	return toIntentResult(s.d.send(ctx))
}

func (s *intentSubject) WorkerAccept(context.Context) (iharness.StepResult, error) {
	return toIntentResult(s.d.accept())
}

func (s *intentSubject) WorkerReject(context.Context) (iharness.StepResult, error) {
	return toIntentResult(s.d.reject())
}

func (s *intentSubject) WorkerRespond(_ context.Context, success bool) (iharness.StepResult, error) {
	return toIntentResult(s.d.respond(success))
}

func (s *intentSubject) HistoryAbort(_ context.Context, reason intent.AbortReason) (iharness.StepResult, error) {
	return toIntentResult(s.d.abort(intentReasonName(reason)))
}

func (s *intentSubject) HistoryAbortAccepted(context.Context) (iharness.StepResult, error) {
	return toIntentResult(s.d.abortAccepted())
}

func (s *intentSubject) HistoryClear(context.Context) (iharness.StepResult, error) {
	return toIntentResult(s.d.clear())
}

func (s *intentSubject) HistoryForceTerminate(context.Context) (iharness.StepResult, error) {
	return toIntentResult(s.d.forceTerminate())
}

func (s *intentSubject) HistoryCommit(ctx context.Context) (iharness.StepResult, error) {
	return toIntentResult(s.d.commit(ctx))
}

func (s *intentSubject) HistoryRollback(ctx context.Context) (iharness.StepResult, error) {
	return toIntentResult(s.d.rollback(ctx))
}

func (s *intentSubject) HistoryCloseWorkflow(context.Context) (iharness.StepResult, error) {
	return toIntentResult(s.d.closeWorkflow())
}

func toIntentResult(st step, err error) (iharness.StepResult, error) {
	if err != nil {
		return iharness.StepResult{}, err
	}
	if st.disabled {
		return iharness.StepResult{Disabled: true}, nil
	}
	result := iharness.StepResult{Facts: toIntentFacts(st.facts)}
	if st.rejected {
		result.Outcome = model.Rejected(uint32(intent.RejectionInvalidArgument))
	}
	return result, nil
}

func toIntentFacts(facts []fact) []model.Fact {
	out := make([]model.Fact, 0, len(facts))
	for _, f := range facts {
		switch f.kind {
		case "Settled":
			out = append(out, intent.SettledFact{Call: must(intentCalls, f.arg)})
		case "RolledBack":
			out = append(out, intent.RolledBackFact{Call: must(intentCalls, f.arg)})
		case "AdmitFailed":
			out = append(out, intent.AdmitFailedFact{Error: must(intentErrorKinds, f.arg)})
		default:
			panic(fmt.Sprintf("the Model has no fact %q", f.kind))
		}
	}
	return out
}

func toIntentStatus(st status) intent.Status {
	switch st.tag {
	case "StageAdmitted":
		return intent.NewStatusStageAdmitted()
	case "StageAccepted":
		return intent.NewStatusStageAccepted()
	case "StageCompleted":
		return intent.NewStatusStageCompleted(must(intentOutcomes, st.arg))
	case "WaitFailed":
		return intent.NewStatusWaitFailed(must(intentErrorKinds, st.arg))
	}
	panic(fmt.Sprintf("the Model has no status %q", st.tag))
}

func (s *intentSubject) Observe(ctx context.Context) (intent.State, error) {
	o, err := s.d.observe(ctx)
	if err != nil {
		return intent.State{}, err
	}
	state := intent.State{
		Phase:          must(intentPhases, o.phase),
		Resident:       o.resident,
		Client:         toIntentStatus(o.client),
		AcceptedEvents: int64(o.acceptedEvents),
		CanAddEvent:    o.canAddEvent,
		Cleared:        o.cleared,
	}
	for _, e := range o.effects {
		state.Effects = state.Effects.Append(intent.Effect{
			Call: must(intentCalls, e.call), Prev: must(intentPhases, e.prev), Sets: toIntentStatus(e.sets),
		})
	}
	return state, nil
}
