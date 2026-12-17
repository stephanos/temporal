package conformance

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/temporalio/umpire/hosts/go/model"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/server/common"
	"go.temporal.io/server/service/history/workflow/update"
	"google.golang.org/protobuf/proto"
	core "temporal.local/umpire/update/update"
	"temporal.local/umpire/update/update/harness"
)

// The Model's entries, as the scenarios of tests_update.py call them.
var (
	admit         model.Entry = core.CallerAdmit{Immediate: true}
	admitBuffered model.Entry = core.CallerAdmit{Immediate: false}
	send          model.Entry = core.HistorySend{}
	accept        model.Entry = core.WorkerAccept{}
	reject        model.Entry = core.WorkerReject{}
	respond       model.Entry = core.WorkerRespond{Success: true}
	abortAccepted model.Entry = core.HistoryAbortAccepted{}
	clear_        model.Entry = core.HistoryClear{}
	forceTerm     model.Entry = core.HistoryForceTerminate{}
	commit        model.Entry = core.HistoryCommit{}
	rollback      model.Entry = core.HistoryRollback{}
	closeWorkflow model.Entry = core.HistoryCloseWorkflow{}
)

func abort(reason string) model.Entry {
	return core.HistoryAbort{Reason: abortReason[reason]}
}

// The Go calls, errors and callbacks the driver logs.
const (
	goFind          = "FindOrCreate(existed=false)"
	goFindAgain     = "FindOrCreate(existed=true)"
	goAdmit         = "Admit(immediate=true)"
	goAdmitBuffered = "Admit(immediate=false)"
	goSend          = "Registry.Send"
	goAcceptMsg     = "OnProtocolMessage(Acceptance)"
	goRejectMsg     = "OnProtocolMessage(Rejection)"
	goRespondMsg    = "OnProtocolMessage(Response)"
	goClose         = "CanAddEvent=false"
	goAbortAccepted = "Registry.AbortAccepted(WorkflowCompleted)"
	goClear         = "Registry.Clear"
	goApply         = "Buffer.Apply"
	goCancel        = "Buffer.Cancel"
)

func goAbort(reason string) string { return "Registry.Abort(" + reason + ")" }

func settled(call string) string    { return "callback Settled(" + call + ")" }
func rolledBack(call string) string { return "callback RolledBack(" + call + ")" }

// wrongState is the error of a message in a state that does not take it.
func wrongState(message, state string) string {
	return "error: invalid state transition attempted for Update " + updateID +
		": received *update." + message + " message while in state " + state
}

// The writes the package makes to the store, with the ids the fake store gives them: the first
// event is 101, and the response written after it is 102.
func wroteAccepted(event int) string {
	return fmt.Sprintf("UpdateAccepted(event %d, message %s/request, sequencing %d, request attached)",
		event, updateID, sequencingEventID)
}

func wroteCompleted(event, accepted int, kind string) string {
	return fmt.Sprintf("UpdateCompleted(event %d, accepted event %d, %s)", event, accepted, kind)
}

var wroteRejected = "UpdateRejected(" + updateID + ")"

var closingError = "error: " + update.AbortedByWorkflowClosingErr.Error()

// A witness is one scenario of tests_update.py on the package: the Model's trace, the Go calls,
// errors and callbacks the driver recorded, and what else the scenario shows of the package.
type witness struct {
	name   string
	steps  []model.Entry
	log    []string
	writes []string // the events and rejections the package wrote to the store
	pin    func(t *testing.T, s *subject)
}

func witnesses() []witness {
	return []witness{
		{
			name:   "accept_and_respond_commit_in_registration_order",
			writes: []string{wroteAccepted(101), wroteCompleted(102, 101, "SUCCESS")},
			steps:  []model.Entry{admit, send, accept, respond, commit},
			log: []string{goFind, goAdmit, goSend, goAcceptMsg, goRespondMsg, goApply,
				settled("ACCEPT"), settled("RESPOND")},
			pin: func(t *testing.T, s *subject) {
				// The Update was sent as the request message of its id, sequenced after the event
				// before the one that started the task, and the acceptance names the event it wrote.
				require.Len(t, s.d.sent, 1)
				require.Equal(t, updateID+"/request", s.d.sent[0].GetId())
				require.Equal(t, updateID, s.d.sent[0].GetProtocolInstanceId())
				require.EqualValues(t, startedEventID-1, s.d.sent[0].GetEventId())
				body, err := s.d.sent[0].GetBody().UnmarshalNew()
				require.NoError(t, err)
				require.True(t, proto.Equal(s.d.request, body))
				require.EqualValues(t, 101, s.d.handle.AcceptedEventID())
			},
		},
		{
			name:   "accept_then_abort_accepted_commit_a_failure",
			writes: []string{wroteAccepted(101)},
			steps:  []model.Entry{admit, send, accept, closeWorkflow, abortAccepted, commit},
			log: []string{goFind, goAdmit, goSend, goAcceptMsg, goClose, goAbortAccepted, goApply,
				settled("ACCEPT"), settled("ABORT")},
		},
		{
			name:   "a_rolled_back_acceptance_from_admitted_restores_admitted",
			writes: []string{wroteAccepted(101)},
			steps:  []model.Entry{admit, accept, rollback},
			log:    []string{goFind, goAdmit, goAcceptMsg, goCancel, rolledBack("ACCEPT")},
			pin: func(t *testing.T, s *subject) {
				require.EqualValues(t, common.EmptyEventID, s.d.handle.AcceptedEventID(), "the rollback forgets the event")
			},
		},
		{
			name:   "a_rolled_back_acceptance_from_sent_restores_sent",
			writes: []string{wroteAccepted(101)},
			steps:  []model.Entry{admit, send, accept, rollback},
			log:    []string{goFind, goAdmit, goSend, goAcceptMsg, goCancel, rolledBack("ACCEPT")},
			pin: func(t *testing.T, s *subject) {
				require.EqualValues(t, common.EmptyEventID, s.d.handle.AcceptedEventID(), "the rollback forgets the event")
			},
		},
		{
			// Clear aborts at once, so a waiter for acceptance returns with the retryable error.
			name:  "clearing_a_sent_update_aborts_it_by_server",
			steps: []model.Entry{admit, send, clear_, rollback, admit},
			log:   []string{goFind, goAdmit, goSend, goClear},
			pin: func(t *testing.T, s *subject) {
				_, err := s.d.handle.WaitLifecycleStage(t.Context(), enumspb.UPDATE_WORKFLOW_EXECUTION_LIFECYCLE_STAGE_ACCEPTED, 0)
				require.ErrorIs(t, err, update.AbortedByServerErr)
			},
		},
		{
			name:   "clearing_an_accepted_update_still_reports_accepted",
			writes: []string{wroteAccepted(101)},
			steps:  []model.Entry{admit, send, accept, commit, clear_},
			log: []string{goFind, goAdmit, goSend, goAcceptMsg, goApply, settled("ACCEPT"),
				goClear},
		},
		{
			// Current server behaviour: Clear skips the provisionally aborted Update and the
			// rollback then restores Sent on a handle that no registry holds. Neither future is
			// set, so a waiter hangs until its own deadline.
			name:   "a_persistence_error_leaves_the_aborted_acceptance_detached_in_sent",
			writes: []string{wroteAccepted(101)},
			steps:  []model.Entry{admit, send, accept, closeWorkflow, abortAccepted, clear_, commit, rollback},
			log: []string{goFind, goAdmit, goSend, goAcceptMsg, goClose, goAbortAccepted, goClear,
				goCancel, rolledBack("ABORT"), rolledBack("ACCEPT")},
			pin: func(t *testing.T, s *subject) {
				require.Zero(t, s.d.registry.Len(), "no registry holds the handle")
				// A waiter for acceptance whose soft timeout has run out is told ADMITTED, as if
				// the Update were merely slow. A zero timeout probes it without waiting: a
				// settled future would answer even then.
				status, err := s.d.handle.WaitLifecycleStage(t.Context(), enumspb.UPDATE_WORKFLOW_EXECUTION_LIFECYCLE_STAGE_ACCEPTED, 0)
				require.NoError(t, err)
				require.Equal(t, enumspb.UPDATE_WORKFLOW_EXECUTION_LIFECYCLE_STAGE_ADMITTED, status.Stage)
				// One whose caller's deadline has passed gets that deadline's error.
				ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
				defer cancel()
				_, err = s.d.handle.WaitLifecycleStage(ctx, enumspb.UPDATE_WORKFLOW_EXECUTION_LIFECYCLE_STAGE_COMPLETED, time.Hour)
				require.ErrorIs(t, err, context.DeadlineExceeded)
			},
		},
		{
			name:  "admission_to_a_closed_store_aborts_with_an_error",
			steps: []model.Entry{closeWorkflow, admit, admit},
			log:   []string{goClose, goFind, goAdmit, closingError, goFindAgain, goAdmit},
		},
		{
			name:  "an_acceptance_after_close_aborts_instead",
			steps: []model.Entry{admit, send, closeWorkflow, accept, commit},
			log: []string{goFind, goAdmit, goSend, goClose, goAcceptMsg, goApply,
				settled("ABORT")},
		},
		{
			name:   "a_response_after_close_aborts_instead",
			writes: []string{wroteAccepted(101)},
			steps:  []model.Entry{admit, send, accept, commit, closeWorkflow, respond, commit},
			log: []string{goFind, goAdmit, goSend, goAcceptMsg, goApply, settled("ACCEPT"), goClose,
				goRespondMsg, goApply, settled("ABORT")},
		},
		{
			// A rejection reads as COMPLETED with the rejection failure: the API has no REJECTED
			// stage, and WaitLifecycleStage checks the outcome future first.
			name:   "a_valid_rejection_completes_the_update",
			writes: []string{wroteRejected},
			steps:  []model.Entry{admit, send, reject, commit},
			log:    []string{goFind, goAdmit, goSend, goRejectMsg, goApply, settled("REJECT")},
			pin: func(t *testing.T, s *subject) {
				status, err := s.d.handle.WaitLifecycleStage(t.Context(), enumspb.UPDATE_WORKFLOW_EXECUTION_LIFECYCLE_STAGE_UNSPECIFIED, 0)
				require.NoError(t, err)
				require.Equal(t, enumspb.UPDATE_WORKFLOW_EXECUTION_LIFECYCLE_STAGE_COMPLETED, status.Stage)
				require.True(t, proto.Equal(rejectionFailure, status.Outcome.GetFailure()))
			},
		},
		{
			name:   "a_rejection_after_close_still_completes_the_update",
			writes: []string{wroteRejected},
			steps:  []model.Entry{admit, send, closeWorkflow, reject, commit},
			log: []string{goFind, goAdmit, goSend, goClose, goRejectMsg, goApply,
				settled("REJECT")},
		},
		{
			// The Model rejects each message with INVALID_ARGUMENT; the package returns an
			// InvalidArgument and fails a soft assertion.
			name:   "a_message_in_the_wrong_state_is_invalid",
			writes: []string{wroteAccepted(101)},
			steps:  []model.Entry{admit, respond, accept, commit, accept, reject},
			log: []string{goFind, goAdmit, goRespondMsg, wrongState("Response", "Admitted"),
				goAcceptMsg, goApply, settled("ACCEPT"),
				goAcceptMsg, wrongState("Acceptance", "Accepted"),
				goRejectMsg, wrongState("Rejection", "Accepted")},
			pin: func(t *testing.T, s *subject) {
				require.Equal(t, []string{
					"failed assertion: invalid state transition attempted",
					"failed assertion: invalid state transition attempted",
					"failed assertion: invalid state transition attempted",
				}, s.d.log.errors)
			},
		},
		{
			name:  "a_buffered_admission_commits_or_rolls_back",
			steps: []model.Entry{admitBuffered, accept, rollback, accept, admitBuffered, commit},
			log: []string{goFind, goAdmitBuffered, goAcceptMsg, wrongState("Acceptance", "ProvisionallyAdmitted"),
				goCancel, rolledBack("ADMIT"), goAcceptMsg, wrongState("Acceptance", "Created"),
				goFindAgain, goAdmitBuffered, goApply, settled("ADMIT")},
		},
		{
			name:   "a_duplicate_acceptance_fails_the_task_and_aborts_the_sent_update",
			writes: []string{wroteAccepted(101)},
			steps:  []model.Entry{admit, send, accept, accept, rollback, abort("WORKFLOW_TASK_FAILED")},
			log: []string{goFind, goAdmit, goSend, goAcceptMsg, goAcceptMsg,
				wrongState("Acceptance", "ProvisionallyAccepted"), goCancel, rolledBack("ACCEPT"),
				goAbort("WorkflowTaskFailed")},
		},
		{
			name:   "a_size_limit_termination_aborts_an_unpersisted_acceptance",
			writes: []string{wroteAccepted(101)},
			steps:  []model.Entry{admit, send, accept, forceTerm, commit, rollback},
			log: []string{goFind, goAdmit, goSend, goAcceptMsg, goAbort("WorkflowCompleted"), goClear,
				goCancel, rolledBack("ACCEPT")},
		},
		{
			name:   "a_trailing_response_after_close_queues_three_callbacks",
			writes: []string{wroteAccepted(101), wroteCompleted(102, 101, "SUCCESS")},
			steps:  []model.Entry{admit, send, accept, respond, closeWorkflow, respond, commit},
			log: []string{goFind, goAdmit, goSend, goAcceptMsg, goRespondMsg, goClose, goRespondMsg,
				goApply, settled("ACCEPT"), settled("RESPOND"), settled("ABORT")},
		},
		{
			name:  "a_continuing_workflow_aborts_a_sent_update_with_workflow_closing",
			steps: []model.Entry{admit, send, abort("WORKFLOW_CONTINUING")},
			log:   []string{goFind, goAdmit, goSend, goAbort("WorkflowContinuing")},
		},
		{
			// An aborted Update stays in the registry until Clear, and a second request for its
			// id finds it (registry.go:86-87 excludes only completed and rejected Updates).
			name:  "a_completed_workflow_aborts_a_sent_update_with_an_error",
			steps: []model.Entry{admit, send, abort("WORKFLOW_COMPLETED")},
			log:   []string{goFind, goAdmit, goSend, goAbort("WorkflowCompleted")},
			pin: func(t *testing.T, s *subject) {
				require.Equal(t, 1, s.d.registry.Len())
				again, existed, err := s.d.registry.FindOrCreate(t.Context(), updateID)
				require.NoError(t, err)
				require.True(t, existed)
				require.Same(t, s.d.handle, again)
			},
		},
		{
			name:   "a_completed_workflow_fails_an_accepted_update",
			writes: []string{wroteAccepted(101)},
			steps:  []model.Entry{admit, send, accept, commit, abort("WORKFLOW_COMPLETED")},
			log: []string{goFind, goAdmit, goSend, goAcceptMsg, goApply, settled("ACCEPT"),
				goAbort("WorkflowCompleted")},
		},
		{
			name:  "a_failed_task_aborts_an_unsent_update_by_server",
			steps: []model.Entry{admit, abort("WORKFLOW_TASK_FAILED")},
			log:   []string{goFind, goAdmit, goAbort("WorkflowTaskFailed")},
		},
	}
}

// startState is the Model's start: the Update is absent and the store is open.
func startState() core.State {
	return core.State{Client: core.NewStatusStageAdmitted(), CanAddEvent: true}
}

func emptyWorld(t testing.TB) core.World {
	t.Helper()
	world, err := core.NewWorld()
	require.NoError(t, err)
	return world
}

// TestWitness drives the package along each scenario of tests_update.py and requires every
// step explained with the full state observed. The log and the pin are what the package did on
// the way.
func TestWitness(t *testing.T) {
	for _, w := range witnesses() {
		t.Run(w.name, func(t *testing.T) {
			s := &subject{}
			harness.Run(t, s, harness.NewTrace(emptyWorld(t), startState(), w.steps...))
			require.Equal(t, w.log, s.d.calls)
			require.Equal(t, w.writes, s.d.writes)
			asserted := 0
			for _, line := range s.d.calls {
				if strings.Contains(line, "invalid state transition attempted") {
					asserted++
				}
			}
			require.Equal(t, asserted, s.d.log.softAsserts, "each InvalidArgument is a failed soft assertion")
			if w.pin != nil {
				w.pin(t, s)
			}
		})
	}
}

// scenarioAction matches a call of a scenario's Update, with its inputs when it has any.
var scenarioAction = regexp.MustCompile(
	`\bu\.(admit|send|accept|reject|respond|abort_accepted|abort|clear|force_terminate|commit|rollback|close_workflow)\b(?:\(([^()]*)\))?`)

// scenarioTraces are the actions each scenario of tests_update.py calls, in order, spelled as the
// Model's entries are but for their actor: `abort(reason=WORKFLOW_COMPLETED)`.
func scenarioTraces(t testing.TB) map[string][]string {
	t.Helper()
	source, err := os.ReadFile("../../python/tests_update.py")
	require.NoError(t, err)
	traces := map[string][]string{}
	header := regexp.MustCompile(`(?m)^@scenario\(.*\)\ndef (\w+)\(u: Update\):\n((?:(?:[ \t].*)?\n)*)`)
	comment := regexp.MustCompile(`#.*`)
	for _, m := range header.FindAllStringSubmatch(string(source), -1) {
		var actions []string
		for _, a := range scenarioAction.FindAllStringSubmatch(comment.ReplaceAllString(m[2], ""), -1) {
			action := a[1]
			if a[2] != "" {
				args := strings.NewReplacer("True", "true", "False", "false", "AbortReason.", "").Replace(a[2])
				action += "(" + args + ")"
			}
			actions = append(actions, action)
		}
		traces[m[1]] = actions
	}
	return traces
}

// TestWitnessesAreTheScenarios requires one witness per scenario of tests_update.py, by name, and
// each to take the scenario's actions in its order.
func TestWitnessesAreTheScenarios(t *testing.T) {
	scenarios := scenarioTraces(t)
	require.Len(t, scenarios, 21)
	names := map[string][]string{}
	for _, w := range witnesses() {
		var actions []string
		for _, e := range w.steps {
			_, action, _ := strings.Cut(e.String(), ".")
			actions = append(actions, action)
		}
		names[w.name] = actions
	}
	require.Equal(t, scenarios, names)
}

// TestWaitersWakeAfterTheOutcome checks the order that update.go:681 and :695 document: a waiter
// for acceptance that wakes when the commit accepts the Update must already find the outcome
// that the same commit settled, so it reads COMPLETED and never ACCEPTED. The waiter is parked on
// the accepted future before the commit. The race that the order prevents is not forced, so a
// regression can slip through a run, but a run that fails is a regression.
func TestWaitersWakeAfterTheOutcome(t *testing.T) {
	for _, c := range []struct {
		name    string
		actions func(context.Context, *driver) []func() (step, error)
		want    func(*testing.T, *update.Status)
	}{
		{"the response settled in the same commit", func(ctx context.Context, d *driver) []func() (step, error) {
			return []func() (step, error){
				func() (step, error) { return d.admit(ctx, true) },
				func() (step, error) { return d.send(ctx) },
				d.accept,
				func() (step, error) { return d.respond(true) },
			}
		}, func(t *testing.T, st *update.Status) {
			require.NotNil(t, st.Outcome.GetSuccess())
		}},
		{"the abort settled in the same commit", func(ctx context.Context, d *driver) []func() (step, error) {
			return []func() (step, error){
				func() (step, error) { return d.admit(ctx, true) },
				func() (step, error) { return d.send(ctx) },
				d.accept,
				d.closeWorkflow,
				d.abortAccepted,
			}
		}, func(t *testing.T, st *update.Status) {
			require.True(t, proto.Equal(update.AcceptedUpdateCompletedWorkflowFailure, st.Outcome.GetFailure()))
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			// The futures' channels are made inside the bubble, so that Wait sees a parked waiter.
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				var d driver
				d.reset(ctx)
				for i, action := range c.actions(ctx, &d) {
					st, err := action()
					require.NoError(t, err)
					require.False(t, st.disabled, "step %d", i)
				}
				woken := make(chan *update.Status, 1)
				go func() {
					st, err := d.handle.WaitLifecycleStage(ctx, enumspb.UPDATE_WORKFLOW_EXECUTION_LIFECYCLE_STAGE_ACCEPTED, time.Hour)
					if err != nil {
						st = nil
					}
					woken <- st
				}()
				synctest.Wait() // the waiter is blocked on the accepted future
				st, err := d.commit(ctx)
				require.NoError(t, err)
				require.False(t, st.disabled)
				got := <-woken
				require.NotNil(t, got)
				require.Equal(t, enumspb.UPDATE_WORKFLOW_EXECUTION_LIFECYCLE_STAGE_COMPLETED, got.Stage)
				c.want(t, got)
			})
		})
	}
}
