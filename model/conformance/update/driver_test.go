package conformance

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"

	commonpb "go.temporal.io/api/common/v1"
	enumspb "go.temporal.io/api/enums/v1"
	failurepb "go.temporal.io/api/failure/v1"
	historypb "go.temporal.io/api/history/v1"
	protocolpb "go.temporal.io/api/protocol/v1"
	"go.temporal.io/api/serviceerror"
	updatepb "go.temporal.io/api/update/v1"
	workflowpb "go.temporal.io/api/workflow/v1"
	persistencespb "go.temporal.io/server/api/persistence/v1"
	"go.temporal.io/server/common/effect"
	"go.temporal.io/server/common/log"
	"go.temporal.io/server/common/log/tag"
	"go.temporal.io/server/service/history/consts"
	"go.temporal.io/server/service/history/workflow/update"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
)

// The driver is the part of the Subject that does not depend on a generated package: it drives
// the unmodified update package and the effect buffer in process, and reports what it saw in
// neutral values whose names are the Model's. subject_test.go and findings_test.go each map
// those to one generated Model.

const (
	updateID          = "update-1"
	startedEventID    = 5
	sequencingEventID = startedEventID - 1 // the event before the one that started the task
	firstEventID      = 100
)

// A step is what one action did, in the Model's terms.
type step struct {
	disabled bool
	rejected bool // the package returned an InvalidArgument that its soft assertion also logged
	facts    []fact
}

// A fact names one of the Model's facts: Settled and RolledBack take a Call, AdmitFailed an
// ErrorKind.
type fact struct{ kind, arg string }

// A status is the Model's Status: StageAdmitted, StageAccepted, StageCompleted with an
// OutcomeKind, or WaitFailed with an ErrorKind.
type status struct{ tag, arg string }

type effectView struct {
	call, prev string
	sets       status
}

type observation struct {
	phase          string
	resident       bool
	client         status
	acceptedEvents int
	effects        []effectView
	canAddEvent    bool
	cleared        bool
}

// faults are the shim's seeded defects: the controls of control_test.go, never set otherwise.
type faults struct {
	commitCancels bool // commit cancels the buffer instead of applying it
	reverseApply  bool // commit replays the buffered effects in reverse order
	clearedCommit bool // after Clear, rollback applies the buffer
}

// The failures the worker's rejection and failed response carry. They differ so that the client's
// outcome tells a rejection from a failed Update.
var (
	rejectionFailure = &failurepb.Failure{Message: "rejection failure"}
	responseFailure  = &failurepb.Failure{Message: "response failure"}
)

// driver is one Update in one registry lifetime over the fakes below.
type driver struct {
	faults faults

	log      *captureLogger
	registry update.Registry
	handle   *update.Update // the first *Update FindOrCreate returned: the client's handle
	events   *eventStore    // writes and effects both go to the buffer
	now      *eventStore    // the same store over effect.Immediate
	buf      *recordingBuffer
	cleared  bool
	canAdd   bool

	// pendingAccepted and durableAccepted count UpdateAccepted events: written, and persisted
	// by a commit.
	pendingAccepted, durableAccepted int
	nextEventID                      int64
	respondKind                      string // the outcome kind of the response being written
	delivering                       string // the protocol message being delivered
	acceptedID                       int64  // the event the last acceptance wrote
	wrote                            string // the write the package made since its last registration

	request *updatepb.Request // the request the Update was admitted with
	sent    []*protocolpb.Message
	// writes are the events and rejections the package wrote to the store, in order.
	writes []string

	// Evidence: the Go calls made, the errors they returned and the callbacks they invoked, in order.
	calls []string
	// invoked is the callbacks of the last commit or rollback, as the Model's facts.
	invoked []fact
	// err is a defect of the shim itself, reported by the step that met it.
	err error
}

func (d *driver) reset(ctx context.Context) {
	*d = driver{faults: d.faults, canAdd: true, nextEventID: firstEventID, log: &captureLogger{}}
	d.buf = &recordingBuffer{d: d}
	d.events = &eventStore{d: d, Controller: d.buf}
	d.now = &eventStore{d: d, Controller: effect.Immediate(ctx)}
	d.registry = update.NewRegistry(fakeUpdateStore{}, update.WithLogger(d.log))
}

func (d *driver) call(format string, args ...any) {
	d.calls = append(d.calls, fmt.Sprintf(format, args...))
}

// goCall logs a call into the package, and forgets the last state change it logged, so that a
// registration is always read against a change the call itself made.
func (d *driver) goCall(format string, args ...any) {
	d.log.transition = nil
	d.call(format, args...)
}

func (d *driver) resident() bool { return d.registry.Len() == 1 }

func (d *driver) closeWorkflow() (step, error) {
	if d.cleared || !d.canAdd {
		return step{disabled: true}, nil
	}
	d.canAdd = false
	d.call("CanAddEvent=false")
	return d.done(nil)
}

func (d *driver) admit(ctx context.Context, immediate bool) (step, error) {
	if d.cleared || !d.resident() && d.log.phase() != "CREATED" {
		return step{disabled: true}, nil
	}
	upd, existed, err := d.registry.FindOrCreate(ctx, updateID)
	if err != nil {
		return step{}, err
	}
	d.call("FindOrCreate(existed=%v)", existed)
	if d.handle == nil {
		d.handle = upd
	}
	store := d.events
	if immediate {
		store = d.now
	}
	d.goCall("Admit(immediate=%v)", immediate)
	d.request = &updatepb.Request{
		Meta:  &updatepb.Meta{UpdateId: updateID},
		Input: &updatepb.Input{Name: "update"},
	}
	err = upd.Admit(d.request, store)
	switch {
	case err == nil:
		return d.done(nil)
	case errors.Is(err, update.AbortedByWorkflowClosingErr):
		d.call("error: %v", err)
		return d.done([]fact{{"AdmitFailed", "WORKFLOW_CLOSING"}})
	}
	return step{}, err
}

func (d *driver) send(ctx context.Context) (step, error) {
	if d.cleared {
		return step{disabled: true}, nil
	}
	d.goCall("Registry.Send")
	messages := d.registry.Send(ctx, false, startedEventID)
	if len(messages) == 0 {
		return step{disabled: true}, nil
	}
	if err := d.checkEnvelope(messages); err != nil {
		return step{}, err
	}
	d.sent = append(d.sent, messages...)
	return d.done(nil)
}

// checkEnvelope requires the outgoing message to be the Update's request, addressed as a worker
// answers it: the one the acceptance and rejection of this driver reply to.
func (d *driver) checkEnvelope(messages []*protocolpb.Message) error {
	if len(messages) != 1 {
		return fmt.Errorf("Send returned %d messages for one Update", len(messages))
	}
	m := messages[0]
	body, err := m.GetBody().UnmarshalNew()
	if err != nil {
		return err
	}
	if m.GetId() != updateID+"/request" || m.GetProtocolInstanceId() != updateID ||
		m.GetEventId() != sequencingEventID || !proto.Equal(body, d.request) {
		return fmt.Errorf("Send returned the envelope %v", m)
	}
	return nil
}

// message delivers one protocol message to the handle. The package reports a message in the wrong
// state as an InvalidArgument and a soft assertion; any other error is the shim's.
func (d *driver) message(name string, body proto.Message) (step, error) {
	if d.cleared || d.registry.Len() == 0 {
		return step{disabled: true}, nil
	}
	packed, err := anypb.New(body)
	if err != nil {
		return step{}, err
	}
	d.delivering = name
	d.goCall("OnProtocolMessage(%s)", name)
	asserted := d.log.softAsserts
	err = d.handle.OnProtocolMessage(&protocolpb.Message{ProtocolInstanceId: updateID, Body: packed}, d.events)
	if err == nil {
		return d.done(nil)
	}
	d.call("error: %v", err)
	var invalid *serviceerror.InvalidArgument
	if errors.As(err, &invalid) && d.log.softAsserts == asserted+1 {
		s, derr := d.done(nil)
		s.rejected = true
		return s, derr
	}
	return step{}, err
}

func (d *driver) accept() (step, error) {
	return d.message("Acceptance", &updatepb.Acceptance{
		AcceptedRequestMessageId:         updateID + "/request",
		AcceptedRequestSequencingEventId: sequencingEventID,
	})
}

func (d *driver) reject() (step, error) {
	return d.message("Rejection", &updatepb.Rejection{
		RejectedRequestMessageId:         updateID + "/request",
		RejectedRequestSequencingEventId: sequencingEventID,
		Failure:                          rejectionFailure,
	})
}

func (d *driver) respond(success bool) (step, error) {
	outcome := &updatepb.Outcome{Value: &updatepb.Outcome_Failure{Failure: responseFailure}}
	d.respondKind = "FAILURE"
	if success {
		outcome = &updatepb.Outcome{Value: &updatepb.Outcome_Success{Success: &commonpb.Payloads{
			Payloads: []*commonpb.Payload{{Data: []byte("ok")}},
		}}}
		d.respondKind = "SUCCESS"
	}
	return d.message("Response", &updatepb.Response{Meta: &updatepb.Meta{UpdateId: updateID}, Outcome: outcome})
}

// The reasons of Registry.Abort, by the Model's names. REGISTRY_CLEARED has no entry: only Clear
// aborts with it.
var abortReasons = map[string]update.AbortReason{
	"WORKFLOW_COMPLETED":   update.AbortReasonWorkflowCompleted,
	"WORKFLOW_CONTINUING":  update.AbortReasonWorkflowContinuing,
	"WORKFLOW_TASK_FAILED": update.AbortReasonWorkflowTaskFailed,
}

func (d *driver) abort(reason string) (step, error) {
	r, ok := abortReasons[reason]
	// Callers abort between workflow-task transactions, so no effect is pending.
	if d.cleared || !ok || d.registry.Len() == 0 || len(d.buf.pairs) > 0 {
		return step{disabled: true}, nil
	}
	d.goCall("Registry.Abort(%s)", r)
	d.registry.Abort(r)
	return d.done(nil)
}

func (d *driver) abortAccepted() (step, error) {
	phase := d.log.phase()
	// RespondWorkflowTaskCompleted aborts accepted Updates once the workflow has closed.
	if d.cleared || d.canAdd || d.registry.Len() == 0 || phase != "PROVISIONALLY_ACCEPTED" && phase != "ACCEPTED" {
		return step{disabled: true}, nil
	}
	d.goCall("Registry.AbortAccepted(WorkflowCompleted)")
	d.registry.AbortAccepted(update.AbortReasonWorkflowCompleted, d.buf)
	return d.done(nil)
}

func (d *driver) clear() (step, error) {
	if d.cleared {
		return step{disabled: true}, nil
	}
	d.goCall("Registry.Clear")
	d.registry.Clear()
	d.cleared = true
	return d.done(nil)
}

// forceTerminate is forceTerminateWorkflow's effect on the registry (context.go:1583): abort with
// WorkflowCompleted, then Clear. The function itself is unexported.
func (d *driver) forceTerminate() (step, error) {
	if d.cleared || !d.canAdd {
		return step{disabled: true}, nil
	}
	d.call("Registry.Abort(WorkflowCompleted)")
	d.registry.Abort(update.AbortReasonWorkflowCompleted)
	d.call("Registry.Clear")
	d.registry.Clear()
	d.cleared = true
	return d.done(nil)
}

// commit persists the transaction's events, then applies the buffer, as RespondWorkflowTaskCompleted
// does once its persist succeeds.
func (d *driver) commit(ctx context.Context) (step, error) {
	if d.cleared || len(d.buf.pairs) == 0 {
		return step{disabled: true}, nil
	}
	d.durableAccepted += d.pendingAccepted
	d.pendingAccepted = 0
	d.invoked = nil
	switch {
	case d.faults.commitCancels:
		d.call("Buffer.Cancel (commit fault)")
		d.buf.cancel(ctx)
	case d.faults.reverseApply:
		d.call("Buffer.Apply in reverse (commit fault)")
		d.buf.applyReversed(ctx)
	default:
		d.call("Buffer.Apply")
		d.buf.apply(ctx)
	}
	return d.done(d.invoked)
}

// rollback discards the transaction's events, then cancels the buffer, as the handler does after
// a persistence error.
func (d *driver) rollback(ctx context.Context) (step, error) {
	if len(d.buf.pairs) == 0 {
		return step{disabled: true}, nil
	}
	d.invoked = nil
	if d.faults.clearedCommit && d.cleared {
		d.call("Buffer.Apply (rollback fault)")
		d.durableAccepted += d.pendingAccepted
		d.pendingAccepted = 0
		d.buf.apply(ctx)
		return d.done(d.invoked)
	}
	d.pendingAccepted = 0
	d.call("Buffer.Cancel")
	d.buf.cancel(ctx)
	return d.done(d.invoked)
}

// done is the result of an action whose Go calls ended: the facts it names, or none, and the
// shim's own error if a fake saw something it does not model.
func (d *driver) done(facts []fact) (step, error) {
	if facts == nil {
		facts = []fact{}
	}
	err := d.err
	d.err = nil
	if err == nil && len(d.log.problems) > 0 {
		err = errors.New(d.log.problems[0])
	}
	d.log.problems = nil
	return step{facts: facts}, err
}

// The client's reading: WaitLifecycleStage with no wait, on the original handle. It returns the
// current stage or outcome without blocking (update.go:163). With no handle the Update has not
// been admitted and the Model's default is StageAdmitted.
func (d *driver) client(ctx context.Context) (status, error) {
	if d.handle == nil {
		return status{tag: "StageAdmitted"}, nil
	}
	st, err := d.handle.WaitLifecycleStage(ctx, enumspb.UPDATE_WORKFLOW_EXECUTION_LIFECYCLE_STAGE_UNSPECIFIED, 0)
	if err != nil {
		var notReady *serviceerror.WorkflowNotReady // the package's workflowTaskFailErr, unexported
		switch {
		case errors.Is(err, update.AbortedByServerErr):
			return status{"WaitFailed", "ABORTED_BY_SERVER"}, nil
		case errors.Is(err, update.AbortedByWorkflowClosingErr):
			return status{"WaitFailed", "WORKFLOW_CLOSING"}, nil
		case errors.Is(err, consts.ErrWorkflowClosing):
			return status{"WaitFailed", "WORKFLOW_CONTINUING"}, nil
		case errors.As(err, &notReady):
			return status{"WaitFailed", "TASK_FAILED"}, nil
		}
		return status{}, fmt.Errorf("the client read an error outside the Model: %w", err)
	}
	switch st.Stage {
	case enumspb.UPDATE_WORKFLOW_EXECUTION_LIFECYCLE_STAGE_ADMITTED:
		return status{tag: "StageAdmitted"}, nil
	case enumspb.UPDATE_WORKFLOW_EXECUTION_LIFECYCLE_STAGE_ACCEPTED:
		return status{tag: "StageAccepted"}, nil
	case enumspb.UPDATE_WORKFLOW_EXECUTION_LIFECYCLE_STAGE_COMPLETED:
		switch failure := st.Outcome.GetFailure(); {
		case st.Outcome.GetSuccess() != nil:
			return status{"StageCompleted", "SUCCESS"}, nil
		case proto.Equal(failure, rejectionFailure):
			return status{"StageCompleted", "REJECTION"}, nil
		case proto.Equal(failure, responseFailure):
			return status{"StageCompleted", "FAILURE"}, nil
		case proto.Equal(failure, update.AcceptedUpdateCompletedWorkflowFailure):
			return status{"StageCompleted", "ABORT_FAILURE"}, nil
		}
	}
	return status{}, fmt.Errorf("the client read a status outside the Model: %v", st)
}

func (d *driver) observe(ctx context.Context) (observation, error) {
	client, err := d.client(ctx)
	if err != nil {
		return observation{}, err
	}
	o := observation{
		phase:          d.log.phase(),
		resident:       d.resident(),
		client:         client,
		acceptedEvents: d.durableAccepted,
		effects:        []effectView{},
		canAddEvent:    d.canAdd,
		cleared:        d.cleared,
	}
	for _, p := range d.buf.pairs {
		o.effects = append(o.effects, effectView{call: p.call, prev: p.prev, sets: p.sets})
	}
	return o, nil
}

// fakeUpdateStore is a workflow with no Updates and a running execution.
type fakeUpdateStore struct{}

func (fakeUpdateStore) VisitUpdates(func(string, *persistencespb.UpdateInfo)) {}
func (fakeUpdateStore) GetUpdateOutcome(context.Context, string) (*updatepb.Outcome, error) {
	return nil, serviceerror.NewNotFound("no update")
}
func (fakeUpdateStore) GetCurrentVersion() int64         { return 0 }
func (fakeUpdateStore) IsWorkflowExecutionRunning() bool { return true }

// eventStore is the package's EventStore over one effect controller. Events are written as the
// package asks and become durable when the driver commits.
type eventStore struct {
	effect.Controller
	d *driver
}

func (s *eventStore) AddWorkflowExecutionUpdateAcceptedEvent(id, messageID string, sequencingID int64, request *updatepb.Request) (*historypb.HistoryEvent, error) {
	d := s.d
	if id != updateID || messageID != updateID+"/request" || sequencingID != sequencingEventID ||
		!proto.Equal(request, d.request) {
		d.err = fmt.Errorf("UpdateAccepted written for %q, message %q, sequencing %d, request %v", id, messageID, sequencingID, request)
	}
	d.pendingAccepted++
	d.nextEventID++
	d.acceptedID = d.nextEventID
	d.wrote = "accepted"
	d.writes = append(d.writes, fmt.Sprintf("UpdateAccepted(event %d, message %s, sequencing %d, request attached)",
		d.nextEventID, messageID, sequencingID))
	return &historypb.HistoryEvent{EventId: d.nextEventID}, nil
}

func (s *eventStore) AddWorkflowExecutionUpdateCompletedEvent(acceptedEventID int64, resp *updatepb.Response) (*historypb.HistoryEvent, error) {
	d := s.d
	d.respondKind = "SUCCESS"
	if resp.GetOutcome().GetFailure() != nil {
		d.respondKind = "FAILURE"
	}
	if acceptedEventID != d.acceptedID || resp.GetMeta().GetUpdateId() != updateID {
		d.err = fmt.Errorf("UpdateCompleted written for accepted event %d (last written %d), update %q",
			acceptedEventID, d.acceptedID, resp.GetMeta().GetUpdateId())
	}
	d.nextEventID++
	d.wrote = "completed"
	d.writes = append(d.writes, fmt.Sprintf("UpdateCompleted(event %d, accepted event %d, %s)",
		d.nextEventID, acceptedEventID, d.respondKind))
	return &historypb.HistoryEvent{EventId: d.nextEventID}, nil
}

func (s *eventStore) AddWorkflowExecutionOptionsUpdatedEvent(
	*workflowpb.VersioningOverride, bool, string, []*commonpb.Callback, []*commonpb.Link, string,
	*commonpb.Priority, *commonpb.TimeSkippingConfig, bool,
	[]*historypb.WorkflowExecutionOptionsUpdatedEventAttributes_WorkflowUpdateOptionsUpdate,
) (*historypb.HistoryEvent, error) {
	// Only AttachCallbacks writes it, and the Model has no such action.
	return nil, errors.New("the shim does not model AddWorkflowExecutionOptionsUpdatedEvent")
}

func (s *eventStore) CanAddEvent() bool { return s.d.canAdd }

func (s *eventStore) RejectWorkflowExecutionUpdate(id string, failure *failurepb.Failure) error {
	if id != updateID || !proto.Equal(failure, rejectionFailure) {
		s.d.err = fmt.Errorf("rejection written for %q with failure %v", id, failure)
	}
	s.d.wrote = "rejected"
	s.d.writes = append(s.d.writes, "UpdateRejected("+id+")")
	return nil
}

func (s *eventStore) HasRequestID(string) bool { return false }

// pair is one OnAfterCommit and OnAfterRollback registration of the package, with what the
// Model's Effect says of it.
type pair struct {
	call, prev string
	sets       status
	commit     func(context.Context)
	rollback   func(context.Context)
}

// recordingBuffer is an effect.Buffer that remembers the pairs registered, so that the driver can
// observe them and say which callbacks an Apply or Cancel invoked.
type recordingBuffer struct {
	d     *driver
	buf   effect.Buffer
	pairs []*pair
}

func (b *recordingBuffer) OnAfterCommit(f func(context.Context)) {
	p, err := b.d.log.registration(b.d)
	if err == nil {
		err = b.d.checkWrite(p.call)
	}
	if err != nil {
		b.d.err = err
		p = &pair{call: "?"}
	}
	p.commit = func(ctx context.Context) {
		b.d.invoked = append(b.d.invoked, fact{"Settled", p.call})
		b.d.call("callback Settled(%s)", p.call)
		f(ctx)
	}
	b.pairs = append(b.pairs, p)
	b.buf.OnAfterCommit(p.commit)
}

// checkWrite requires the registration of a call to follow the store write that makes it durable,
// and no other: an acceptance writes UpdateAccepted, a response UpdateCompleted and a rejection
// tells the store, while an admission and an abort write nothing.
func (d *driver) checkWrite(call string) error {
	want := map[string]string{"ACCEPT": "accepted", "RESPOND": "completed", "REJECT": "rejected"}[call]
	got := d.wrote
	d.wrote = ""
	if got != want {
		return fmt.Errorf("%s registered callbacks after the store write %q, not %q", call, got, want)
	}
	return nil
}

func (b *recordingBuffer) OnAfterRollback(f func(context.Context)) {
	if len(b.pairs) == 0 || b.pairs[len(b.pairs)-1].rollback != nil {
		b.d.err = errors.New("OnAfterRollback was registered without its OnAfterCommit")
		return
	}
	p := b.pairs[len(b.pairs)-1]
	p.rollback = func(ctx context.Context) {
		b.d.invoked = append(b.d.invoked, fact{"RolledBack", p.call})
		b.d.call("callback RolledBack(%s)", p.call)
		f(ctx)
	}
	b.buf.OnAfterRollback(p.rollback)
}

func (b *recordingBuffer) apply(ctx context.Context) {
	b.pairs = nil
	b.buf.Apply(ctx)
}

func (b *recordingBuffer) cancel(ctx context.Context) {
	pairs := b.pairs
	b.pairs = nil
	if !b.buf.Cancel(ctx) && len(pairs) > 0 {
		b.d.err = errors.New("Cancel invoked nothing for a pending pair")
	}
}

// applyReversed is the fault of commit: the buffered effects run last first.
func (b *recordingBuffer) applyReversed(ctx context.Context) {
	var reversed effect.Buffer
	for i := len(b.pairs) - 1; i >= 0; i-- {
		reversed.OnAfterCommit(b.pairs[i].commit)
	}
	b.pairs, b.buf = nil, effect.Buffer{}
	reversed.Apply(ctx)
}

// captureLogger is the package's logger. The Model's phase is the last state the package logged,
// and a failed soft assertion is the package's own report of a message in the wrong state.
type captureLogger struct {
	last        string // the state the package last logged, in the Model's spelling
	transition  *[2]string
	errors      []string // every message logged at Error
	problems    []string // log lines that do not name this Update and a state change
	softAsserts int
}

var _ log.Logger = (*captureLogger)(nil)

func (l *captureLogger) Debug(msg string, tags ...tag.Tag) {
	if msg != "update state change" {
		return
	}
	var from, to, id string
	for _, t := range tags {
		switch t.Key() {
		case "from-state":
			from = modelName(fmt.Sprint(t.Value()))
		case "to-state":
			to = modelName(fmt.Sprint(t.Value()))
		case "update-id":
			id = fmt.Sprint(t.Value())
		}
	}
	if id != updateID || from == "" || to == "" || from == to {
		l.problems = append(l.problems, fmt.Sprintf("update state change for %q from %q to %q", id, from, to))
		return
	}
	l.last = to
	l.transition = &[2]string{from, to}
}

func (l *captureLogger) Error(msg string, _ ...tag.Tag) {
	l.errors = append(l.errors, msg)
	if strings.HasPrefix(msg, "failed assertion: invalid state transition attempted") {
		l.softAsserts++
	}
}

func (*captureLogger) Info(string, ...tag.Tag)   {}
func (*captureLogger) Warn(string, ...tag.Tag)   {}
func (*captureLogger) DPanic(string, ...tag.Tag) {}
func (*captureLogger) Panic(string, ...tag.Tag)  {}
func (*captureLogger) Fatal(string, ...tag.Tag)  {}

// phase is the Model's phase: the last state logged, and CREATED until one is.
func (l *captureLogger) phase() string {
	if l.last == "" {
		return "CREATED"
	}
	return l.last
}

// registration is the Model's Effect for the callbacks the package registers right after the
// state change it logged last. The commit callback's own effect is the Model's `sets`.
func (l *captureLogger) registration(d *driver) (*pair, error) {
	t := l.transition
	l.transition = nil
	if t == nil {
		return nil, errors.New("callbacks were registered without a state change")
	}
	p := &pair{prev: t[0]}
	switch t[1] {
	case "PROVISIONALLY_ADMITTED":
		p.call, p.sets = "ADMIT", status{tag: "StageAdmitted"}
	case "PROVISIONALLY_ACCEPTED":
		p.call, p.sets = "ACCEPT", status{tag: "StageAccepted"}
	case "PROVISIONALLY_COMPLETED":
		// A rejection and a response both change to this state.
		if d.delivering == "Rejection" {
			p.call, p.sets = "REJECT", status{"StageCompleted", "REJECTION"}
		} else {
			p.call, p.sets = "RESPOND", status{"StageCompleted", d.respondKind}
		}
	case "PROVISIONALLY_ABORTED":
		// A buffered abort has the reason WorkflowCompleted: reasonStateMatrix (abort_reason.go) fails
		// an Update that was accepted and closes the waiters of one that was not.
		p.call = "ABORT"
		switch t[0] {
		case "CREATED", "PROVISIONALLY_ADMITTED", "ADMITTED", "SENT":
			p.sets = status{"WaitFailed", "WORKFLOW_CLOSING"}
		default:
			p.sets = status{"StageCompleted", "ABORT_FAILURE"}
		}
	default:
		return nil, fmt.Errorf("callbacks were registered after a change to %s", t[1])
	}
	return p, nil
}

// modelName is a package state's name in the Model's spelling: ProvisionallyAdmitted is
// PROVISIONALLY_ADMITTED.
func modelName(s string) string {
	var b strings.Builder
	for i, r := range s {
		if i > 0 && unicode.IsUpper(r) {
			b.WriteByte('_')
		}
		b.WriteRune(unicode.ToUpper(r))
	}
	return b.String()
}

// enumValues is a generated enum's values by the Model's member names, read from the enum's own
// order so that no table of names is written twice.
func enumValues[E ~uint32, O interface{ AppendText([]byte, E) []byte }]() map[string]E {
	var order O
	values := map[string]E{}
	for v := E(0); ; v++ {
		name := string(order.AppendText(nil, v))
		if name == "?" {
			return values
		}
		values[name] = v
	}
}

// must is the value of a Model name, and a panic for a name the Model lacks, so that a renamed
// member fails loudly.
func must[E any](values map[string]E, name string) E {
	v, ok := values[name]
	if !ok {
		panic(fmt.Sprintf("the Model has no member %q", name))
	}
	return v
}
