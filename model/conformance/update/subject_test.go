package conformance

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/temporalio/umpire/hosts/go/model"
	core "temporal.local/umpire/update/update"
	"temporal.local/umpire/update/update/harness"
)

// ReviewedIRHash is the IRHash of the Model whose observation map README.md's field map was
// reviewed against. A regenerated Model with another hash fails TestGuard until the mapping is
// reviewed again.
const ReviewedIRHash = "1454f089421664df409eddb9a294a07020e7ffe1a43fcb271bb5ad60ac208db2"

// RealizeVersion names this mapping; bump N whenever the mapping changes.
const RealizeVersion = "temporal-update-subject/1"

func TestGuard(t *testing.T) {
	require.Equal(t, ReviewedIRHash, core.IRHash,
		"the generated Model changed: review the observation map and README.md's field map, then update ReviewedIRHash and RealizeVersion")
}

// TestIdentity requires that a judged run of this Subject names the reviewed Model and the
// generator that wrote it.
func TestIdentity(t *testing.T) {
	res := harness.Run(t, &subject{}, harness.NewTrace(emptyWorld(t), startState()))
	require.Equal(t, ReviewedIRHash, res.Run.GetIrHash())
	require.Equal(t, core.GeneratorVersion, res.Run.GetGeneratorVersion())
	t.Logf("%s, %s, IRHash %s", RealizeVersion, core.GeneratorVersion, core.IRHash)
}

// The generated Model's enums by member name.
var (
	phases      = enumValues[core.Phase, core.PhaseOrder]()
	calls       = enumValues[core.Call, core.CallOrder]()
	outcomes    = enumValues[core.OutcomeKind, core.OutcomeKindOrder]()
	errorKinds  = enumValues[core.ErrorKind, core.ErrorKindOrder]()
	abortReason = enumValues[core.AbortReason, core.AbortReasonOrder]()
)

// reasonNames is the reverse of abortReason: the Model's name for a reason the harness passes.
func reasonName(r core.AbortReason) string {
	for name, v := range abortReason {
		if v == r {
			return name
		}
	}
	panic(fmt.Sprintf("the Model has no abort reason %d", r))
}

// subject is the update package and the effect buffer over the shim's fakes, one method per Model
// action. The harness's own errors are the shim's.
type subject struct{ d driver }

var _ harness.Subject = (*subject)(nil)

func (s *subject) Reset(ctx context.Context, _ core.World, start core.State) error {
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

func (s *subject) CallerAdmit(ctx context.Context, immediate bool) (harness.StepResult, error) {
	return toResult(s.d.admit(ctx, immediate))
}

func (s *subject) HistorySend(ctx context.Context) (harness.StepResult, error) {
	return toResult(s.d.send(ctx))
}

func (s *subject) WorkerAccept(context.Context) (harness.StepResult, error) {
	return toResult(s.d.accept())
}

func (s *subject) WorkerReject(context.Context) (harness.StepResult, error) {
	return toResult(s.d.reject())
}

func (s *subject) WorkerRespond(_ context.Context, success bool) (harness.StepResult, error) {
	return toResult(s.d.respond(success))
}

func (s *subject) HistoryAbort(_ context.Context, reason core.AbortReason) (harness.StepResult, error) {
	return toResult(s.d.abort(reasonName(reason)))
}

func (s *subject) HistoryAbortAccepted(context.Context) (harness.StepResult, error) {
	return toResult(s.d.abortAccepted())
}

func (s *subject) HistoryClear(context.Context) (harness.StepResult, error) {
	return toResult(s.d.clear())
}

func (s *subject) HistoryForceTerminate(context.Context) (harness.StepResult, error) {
	return toResult(s.d.forceTerminate())
}

func (s *subject) HistoryCommit(ctx context.Context) (harness.StepResult, error) {
	return toResult(s.d.commit(ctx))
}

func (s *subject) HistoryRollback(ctx context.Context) (harness.StepResult, error) {
	return toResult(s.d.rollback(ctx))
}

func (s *subject) HistoryCloseWorkflow(context.Context) (harness.StepResult, error) {
	return toResult(s.d.closeWorkflow())
}

// toResult is the Model's result of a step: the package refuses only a message in the wrong
// state, which the Model rejects, and the shim disables the steps the Model does.
func toResult(st step, err error) (harness.StepResult, error) {
	if err != nil {
		return harness.StepResult{}, err
	}
	if st.disabled {
		return harness.StepResult{Disabled: true}, nil
	}
	result := harness.StepResult{Facts: toFacts(st.facts)}
	if st.rejected {
		result.Outcome = model.Rejected(uint32(core.RejectionInvalidArgument))
	}
	return result, nil
}

func toFacts(facts []fact) []model.Fact {
	out := make([]model.Fact, 0, len(facts))
	for _, f := range facts {
		switch f.kind {
		case "Settled":
			out = append(out, core.SettledFact{Call: must(calls, f.arg)})
		case "RolledBack":
			out = append(out, core.RolledBackFact{Call: must(calls, f.arg)})
		case "AdmitFailed":
			out = append(out, core.AdmitFailedFact{Error: must(errorKinds, f.arg)})
		default:
			panic(fmt.Sprintf("the Model has no fact %q", f.kind))
		}
	}
	return out
}

func toStatus(st status) core.Status {
	switch st.tag {
	case "StageAdmitted":
		return core.NewStatusStageAdmitted()
	case "StageAccepted":
		return core.NewStatusStageAccepted()
	case "StageCompleted":
		return core.NewStatusStageCompleted(must(outcomes, st.arg))
	case "WaitFailed":
		return core.NewStatusWaitFailed(must(errorKinds, st.arg))
	}
	panic(fmt.Sprintf("the Model has no status %q", st.tag))
}

// Observe is the whole state, in the Model's types.
func (s *subject) Observe(ctx context.Context) (core.State, error) {
	o, err := s.d.observe(ctx)
	if err != nil {
		return core.State{}, err
	}
	state := core.State{
		Phase:          must(phases, o.phase),
		Resident:       o.resident,
		Client:         toStatus(o.client),
		AcceptedEvents: int64(o.acceptedEvents),
		CanAddEvent:    o.canAddEvent,
		Cleared:        o.cleared,
	}
	for _, e := range o.effects {
		state.Effects = state.Effects.Append(core.Effect{
			Call: must(calls, e.call), Prev: must(phases, e.prev), Sets: toStatus(e.sets),
		})
	}
	return state, nil
}
