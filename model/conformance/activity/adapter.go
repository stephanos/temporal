// Package activity binds the Activity Model (model/python/activity.py) to the Temporal frontend
// through a hand-written driver.Adapter and driver.Assigner. It speaks Temporal's own request and
// response types and the generated Model's own constants and entries; README.md maps every
// field it touches.
package activity

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/google/uuid"
	activitypb "go.temporal.io/api/activity/v1"
	commonpb "go.temporal.io/api/common/v1"
	enumspb "go.temporal.io/api/enums/v1"
	failurepb "go.temporal.io/api/failure/v1"
	taskqueuepb "go.temporal.io/api/taskqueue/v1"
	"go.temporal.io/api/workflowservice/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/temporalio/umpire/hosts/go/driver"
	irv1 "github.com/temporalio/umpire/hosts/go/gen/umpire/ir/v1"
	judgev1 "github.com/temporalio/umpire/hosts/go/gen/umpire/judge/v1"
	"github.com/temporalio/umpire/hosts/go/model"

	core "temporal.local/umpire/activity/activity"
	"temporal.local/umpire/activity/activity/wire"
)

// ReviewedIRHash is the IRHash of the Model whose field ids this adapter was reviewed against.
// A regenerated Model with another hash fails TestGuard until the mapping is reviewed again.
const ReviewedIRHash = "74ed404727de32d02fdea4c7379424ae74363ce82c9e9e2345304fabff5e2a04"

// RealizeVersion names this mapping; bump N whenever the mapping changes.
const RealizeVersion = "temporal-activity-adapter/3"

// The state fields a Describe shows, by their ids in the reviewed Model.
const (
	fieldPhase           uint32 = 26
	fieldAttempt         uint32 = 27
	fieldCancelRequested uint32 = 28
)

const (
	service         = "/temporal.api.workflowservice.v1.WorkflowService/"
	methodStart     = service + "StartActivityExecution"
	methodDescribe  = service + "DescribeActivityExecution"
	methodCancel    = service + "RequestCancelActivityExecution"
	methodPoll      = service + "PollActivityTaskQueue"
	methodCompleted = service + "RespondActivityTaskCompleted"
	methodFailed    = service + "RespondActivityTaskFailed"
)

var declarations = map[string]string{
	methodStart:     "WorkflowService.StartActivityExecution",
	methodDescribe:  "WorkflowService.DescribeActivityExecution",
	methodCancel:    "WorkflowService.RequestCancelActivityExecution",
	methodPoll:      "WorkflowService.PollActivityTaskQueue",
	methodCompleted: "WorkflowService.RespondActivityTaskCompleted",
	methodFailed:    "WorkflowService.RespondActivityTaskFailed",
}

const (
	activityType = "umpire-activity"
	identity     = "umpire-activity-worker"
)

// Fixture is one case's policy: the Model World and the Start options are both derived from it,
// so they cannot drift apart. A deadline of n ticks is n*Tick on the server.
type Fixture struct {
	MaximumAttempts  int64
	ScheduleToStart  model.Option[int64]
	StartToClose     model.Option[int64]
	ScheduleToClose  model.Option[int64]
	HeartbeatTimeout model.Option[int64]
	// Tick is the wall time of one Deadline.tick.
	Tick time.Duration
	// RetryInterval is the server's fixed retry backoff, which the Model does not represent.
	RetryInterval time.Duration
}

// World is the fixture's Model World: the server's effective settings for its Start options
// (chasm/lib/activity/validator.go). A zero timeout is unset, as on the server, and a negative
// one is an error. A schedule-to-close supplies an unset schedule-to-start and start-to-close
// and caps them when they are set, and start-to-close caps a set heartbeat. A standalone
// activity has no run timeout, so without a schedule-to-close the others stay as set.
func (f Fixture) World() (core.World, error) {
	var timeouts [4]model.Option[int64]
	for i, o := range []model.Option[int64]{f.ScheduleToStart, f.StartToClose, f.ScheduleToClose, f.HeartbeatTimeout} {
		n, ok := o.Get()
		switch {
		case ok && n < 0:
			return core.World{}, fmt.Errorf("the fixture's timeout %d is negative: %d ticks", i, n)
		case ok && n > 0:
			timeouts[i] = o
		}
	}
	scheduleToStart, startToClose, scheduleToClose, heartbeat := timeouts[0], timeouts[1], timeouts[2], timeouts[3]
	if !startToClose.IsSome() && !scheduleToClose.IsSome() {
		return core.World{}, fmt.Errorf("the fixture sets neither start_to_close nor schedule_to_close")
	}
	if scheduleToClose.IsSome() {
		scheduleToStart = capped(scheduleToStart, scheduleToClose)
		startToClose = capped(startToClose, scheduleToClose)
	}
	if heartbeat.IsSome() {
		heartbeat = capped(heartbeat, startToClose)
	}
	return core.NewWorld(f.MaximumAttempts, scheduleToStart, startToClose, scheduleToClose, heartbeat)
}

// capped is d capped by the set bound, or the bound when d is unset.
func capped(d, bound model.Option[int64]) model.Option[int64] {
	n, ok := d.Get()
	if !ok {
		return bound
	}
	return model.Some(min(n, bound.Or(n)))
}

func (f Fixture) timeout(ticks model.Option[int64]) *durationpb.Duration {
	n, ok := ticks.Get()
	if !ok {
		return nil
	}
	return durationpb.New(time.Duration(n) * f.Tick)
}

// Adapter is the hand-written adapter. It holds no run state: an answer's attempt comes from
// its binding's delivery, and the driver routes answers by binding.
type Adapter struct {
	Namespace string
	Fixture   Fixture
}

var (
	_ driver.Adapter  = (*Adapter)(nil)
	_ driver.Assigner = (*Adapter)(nil)
)

// Identity is the generated Model's identity and this mapping's version and hash.
func (a *Adapter) Identity() driver.Identity {
	sum := sha256.Sum256([]byte(RealizeVersion))
	return driver.Identity{
		IRHash:           core.IRHash,
		GeneratorVersion: core.GeneratorVersion,
		RealizationHash:  hex.EncodeToString(sum[:]),
		RealizeVersion:   RealizeVersion,
	}
}

func call(method string, request proto.Message) driver.Call {
	return driver.Call{Method: method, Request: request}
}

// Start starts the activity whose id and task queue are both key.
func (a *Adapter) Start(key string) driver.Call {
	f := a.Fixture
	return call(methodStart, &workflowservice.StartActivityExecutionRequest{
		Namespace:              a.Namespace,
		Identity:               identity,
		RequestId:              uuid.NewString(),
		ActivityId:             key,
		ActivityType:           &commonpb.ActivityType{Name: activityType},
		TaskQueue:              &taskqueuepb.TaskQueue{Name: key},
		ScheduleToCloseTimeout: f.timeout(f.ScheduleToClose),
		ScheduleToStartTimeout: f.timeout(f.ScheduleToStart),
		StartToCloseTimeout:    f.timeout(f.StartToClose),
		HeartbeatTimeout:       f.timeout(f.HeartbeatTimeout),
		RetryPolicy: &commonpb.RetryPolicy{
			InitialInterval:    durationpb.New(f.RetryInterval),
			BackoffCoefficient: 1,
			MaximumInterval:    durationpb.New(f.RetryInterval),
			MaximumAttempts:    int32(f.MaximumAttempts),
		},
	})
}

// Reads is the one read: Describe with the outcome.
func (a *Adapter) Reads(key string) []driver.Call {
	return []driver.Call{call(methodDescribe, &workflowservice.DescribeActivityExecutionRequest{
		Namespace:      a.Namespace,
		ActivityId:     key,
		IncludeOutcome: true,
	})}
}

// Polls is empty: the worker polls only on plan entries, through the assign.
func (a *Adapter) Polls(string) []driver.Call { return nil }

// Probes is empty: the mapping has no contract rules.
func (a *Adapter) Probes(string) []driver.Probe { return nil }

func (a *Adapter) poll(key string) driver.Call {
	return call(methodPoll, &workflowservice.PollActivityTaskQueueRequest{
		Namespace: a.Namespace,
		TaskQueue: &taskqueuepb.TaskQueue{Name: key, Kind: enumspb.TASK_QUEUE_KIND_NORMAL},
		Identity:  identity,
	})
}

// Request is the request that drives e. Worker.record_heartbeat, Worker.respond_canceled and
// Deadline.tick have no mapping.
func (a *Adapter) Request(e model.Entry, key string) (driver.Call, error) {
	switch e := e.(type) {
	case core.CallerRequestCancel:
		return call(methodCancel, &workflowservice.RequestCancelActivityExecutionRequest{
			Namespace:  a.Namespace,
			ActivityId: key,
			Identity:   identity,
			RequestId:  uuid.NewString(),
		}), nil
	case core.MatchingPoll:
		return a.poll(key), nil
	case core.WorkerRespondCompleted, core.WorkerRespondFailed:
		return a.Answer(e, "", key)
	}
	return driver.Call{}, fmt.Errorf("the activity adapter maps no request for %v", e)
}

// Response is an empty response of method.
func (a *Adapter) Response(method string) (proto.Message, error) {
	switch method {
	case methodStart:
		return &workflowservice.StartActivityExecutionResponse{}, nil
	case methodDescribe:
		return &workflowservice.DescribeActivityExecutionResponse{}, nil
	case methodCancel:
		return &workflowservice.RequestCancelActivityExecutionResponse{}, nil
	case methodPoll:
		return &workflowservice.PollActivityTaskQueueResponse{}, nil
	case methodCompleted:
		return &workflowservice.RespondActivityTaskCompletedResponse{}, nil
	case methodFailed:
		return &workflowservice.RespondActivityTaskFailedResponse{}, nil
	}
	return nil, fmt.Errorf("the activity adapter maps no method %s", method)
}

// Key is the activity id of a client request and the task queue of a poll, which each case
// sets to the same value. An answer carries only its token; the driver routes it by binding.
func (a *Adapter) Key(c driver.Call) (string, error) {
	var key string
	switch r := c.Request.(type) {
	case *workflowservice.StartActivityExecutionRequest:
		key = r.GetActivityId()
	case *workflowservice.DescribeActivityExecutionRequest:
		key = r.GetActivityId()
	case *workflowservice.RequestCancelActivityExecutionRequest:
		key = r.GetActivityId()
	case *workflowservice.PollActivityTaskQueueRequest:
		key = r.GetTaskQueue().GetName()
	}
	if key == "" {
		return "", &driver.Refusal{Declaration: declarations[c.Method], Message: "the request carries no key"}
	}
	return key, nil
}

// Evidence is the entry a drive names: only the cancel request is a drive.
func (a *Adapter) Evidence(c driver.Call) (model.Entry, error) {
	if _, ok := c.Request.(*workflowservice.RequestCancelActivityExecutionRequest); ok {
		return core.CallerRequestCancel{}, nil
	}
	return nil, &driver.Refusal{Declaration: declarations[c.Method], Message: "the method is not a drive"}
}

func entryProto(e model.Entry) (*judgev1.Entry, error) {
	p, err := wire.EntryToProto(e)
	if err != nil {
		return nil, fmt.Errorf("the activity adapter cannot encode %v: %w", e, err)
	}
	return p, nil
}

func reach(e *judgev1.Entry, outcome *irv1.Outcome) *judgev1.Event {
	return &judgev1.Event{Projection: &judgev1.Event_Reach{Reach: &judgev1.Reach{
		Evidence: []*judgev1.Evidence{{Entry: e, Outcome: outcome}},
	}}}
}

func unrepresentable(o driver.Observation, reason string) driver.Observation {
	o.Event = &judgev1.Event{Projection: &judgev1.Event_Candidates{Candidates: &judgev1.Candidates{}}}
	o.Reason = reason
	return o
}

var (
	accepted  = wire.OutcomeToProto(model.Accepted)
	notFound  = wire.OutcomeToProto(model.Rejected(uint32(core.RejectionNotFound)))
	condition = wire.OutcomeToProto(model.Rejected(uint32(core.RejectionFailedPrecondition)))
)

// Observe is what c shows the Model. Answer calls show only their declaration: the driver
// routes them to ObserveAnswer.
func (a *Adapter) Observe(c driver.Call) (driver.Observation, error) {
	o := driver.Observation{Declaration: declarations[c.Method]}
	if o.Declaration == "" {
		return driver.Observation{}, nil
	}
	switch c.Method {
	case methodStart:
		return a.observeStart(c, o)
	case methodDescribe:
		if c.Code != 0 {
			return o, &driver.Refusal{Declaration: o.Declaration, Message: fmt.Sprintf("status %d: %s", c.Code, c.Message)}
		}
		return a.observeDescribe(c.Response.(*workflowservice.DescribeActivityExecutionResponse), o)
	case methodCancel:
		e, err := entryProto(core.CallerRequestCancel{})
		if err != nil {
			return o, err
		}
		switch codes.Code(c.Code) {
		case codes.OK:
			o.Event = reach(e, accepted)
		case codes.NotFound:
			o.Event = reach(e, notFound)
		case codes.FailedPrecondition:
			o.Event = reach(e, condition)
		default:
			o = unrepresentable(o, fmt.Sprintf("status %d (%s) is not in the cancel status table", c.Code, c.Message))
		}
	case methodPoll:
		d, err := a.Delivery(c)
		if err != nil || d.Entry == nil {
			return o, err
		}
		e, err := entryProto(d.Entry)
		if err != nil {
			return o, err
		}
		o.Event = reach(e, accepted)
	}
	return o, nil
}

// observeStart is the World's single declared start, once the server says it started a run.
// The checking Describe that follows confirms it.
func (a *Adapter) observeStart(c driver.Call, o driver.Observation) (driver.Observation, error) {
	if c.Code != 0 {
		return o, nil
	}
	r := c.Response.(*workflowservice.StartActivityExecutionResponse)
	if !r.GetStarted() || r.GetRunId() == "" {
		return o, &driver.Refusal{Declaration: o.Declaration, Message: fmt.Sprintf("started=%t run id %q: the start did not start a run", r.GetStarted(), r.GetRunId())}
	}
	w, err := a.Fixture.World()
	if err != nil {
		return o, err
	}
	starts, err := core.Model{}.Starts(&w)
	if err != nil {
		return o, err
	}
	if len(starts) != 1 {
		return o, fmt.Errorf("the fixture's World has %d starts, not one", len(starts))
	}
	o.Start = wire.StateToProto(starts[0])
	return o, nil
}

// project maps Describe's status, run state and attempt to the Model's phase, attempt and
// cancel_requested; the budgets are not shown. A pending cancellation is only ever observed
// while an attempt runs: the server cancels an activity without one at once.
func project(info *activitypb.ActivityExecutionInfo) (core.State, bool) {
	s := core.State{Attempt: int64(info.GetAttempt())}
	switch info.GetStatus() {
	case enumspb.ACTIVITY_EXECUTION_STATUS_RUNNING:
		switch info.GetRunState() {
		case enumspb.PENDING_ACTIVITY_STATE_SCHEDULED:
			s.Phase = core.PhaseScheduled
		case enumspb.PENDING_ACTIVITY_STATE_STARTED:
			s.Phase = core.PhaseStarted
		case enumspb.PENDING_ACTIVITY_STATE_CANCEL_REQUESTED:
			s.Phase, s.CancelRequested = core.PhaseStarted, true
		default:
			return core.State{}, false
		}
	case enumspb.ACTIVITY_EXECUTION_STATUS_COMPLETED:
		s.Phase = core.PhaseCompleted
	case enumspb.ACTIVITY_EXECUTION_STATUS_FAILED:
		s.Phase = core.PhaseFailed
	case enumspb.ACTIVITY_EXECUTION_STATUS_CANCELED:
		s.Phase = core.PhaseCanceled
	case enumspb.ACTIVITY_EXECUTION_STATUS_TIMED_OUT:
		s.Phase = core.PhaseTimedOut
	default:
		return core.State{}, false
	}
	return s, true
}

// current is the projected fields of s, as the generated wire encodes them.
func current(s core.State) *judgev1.Current {
	var fields []*irv1.Binding
	for _, f := range wire.StateToProto(s).GetFields() {
		switch f.GetId() {
		case fieldPhase, fieldAttempt, fieldCancelRequested:
			fields = append(fields, f)
		}
	}
	return &judgev1.Current{Fields: fields}
}

// tick is the hidden action a status read admits: time passes between calls.
func tick() (*judgev1.HiddenActions, error) {
	e, err := entryProto(core.DeadlineTick{})
	if err != nil {
		return nil, err
	}
	return &judgev1.HiddenActions{ActionIds: []uint32{e.GetActionId()}}, nil
}

// observeDescribe projects status, run state and attempt into a Reach that admits hidden
// Deadline.tick steps before the state it shows.
func (a *Adapter) observeDescribe(r *workflowservice.DescribeActivityExecutionResponse, o driver.Observation) (driver.Observation, error) {
	info := r.GetInfo()
	s, ok := project(info)
	if !ok {
		return unrepresentable(o, fmt.Sprintf("status %v run state %v has no phase", info.GetStatus(), info.GetRunState())), nil
	}
	hidden, err := tick()
	if err != nil {
		return o, err
	}
	o.Event = &judgev1.Event{Projection: &judgev1.Event_Reach{Reach: &judgev1.Reach{
		MatchFields: current(s),
		Hidden:      hidden,
	}}}
	return o, nil
}

// Assignments is the one assign: the poll of the case's task queue.
func (a *Adapter) Assignments(key string) []driver.Call { return []driver.Call{a.poll(key)} }

// Delivery is a poll's token and Matching.poll at the delivered attempt. An OK poll with an
// empty token is the long poll's expiry: idle.
func (a *Adapter) Delivery(c driver.Call) (driver.Delivery, error) {
	if c.Code != 0 {
		return driver.Delivery{}, nil
	}
	r := c.Response.(*workflowservice.PollActivityTaskQueueResponse)
	if len(r.GetTaskToken()) == 0 {
		return driver.Delivery{}, nil
	}
	return driver.Delivery{Token: string(r.GetTaskToken()), Entry: core.MatchingPoll{Attempt: int64(r.GetAttempt())}}, nil
}

// Answer is the answer request for e carrying token.
func (a *Adapter) Answer(e model.Entry, token, _ string) (driver.Call, error) {
	switch e := e.(type) {
	case core.WorkerRespondCompleted:
		return call(methodCompleted, &workflowservice.RespondActivityTaskCompletedRequest{
			Namespace: a.Namespace,
			TaskToken: []byte(token),
			Identity:  identity,
		}), nil
	case core.WorkerRespondFailed:
		return call(methodFailed, &workflowservice.RespondActivityTaskFailedRequest{
			Namespace: a.Namespace,
			TaskToken: []byte(token),
			Identity:  identity,
			Failure: &failurepb.Failure{
				Message: "umpire activity failure",
				FailureInfo: &failurepb.Failure_ApplicationFailureInfo{
					ApplicationFailureInfo: &failurepb.ApplicationFailureInfo{NonRetryable: !e.Retryable},
				},
			},
		}), nil
	}
	return driver.Call{}, fmt.Errorf("no answer covers %v", e)
}

// Answers lists the answer methods.
func (a *Adapter) Answers() []string { return []string{methodCompleted, methodFailed} }

// AssignOf is the poll, whose deliveries every answer ends.
func (a *Adapter) AssignOf(string) string { return methodPoll }

// Token is an answer's task token.
func (a *Adapter) Token(c driver.Call) (string, error) {
	var token []byte
	switch r := c.Request.(type) {
	case *workflowservice.RespondActivityTaskCompletedRequest:
		token = r.GetTaskToken()
	case *workflowservice.RespondActivityTaskFailedRequest:
		token = r.GetTaskToken()
	}
	if len(token) == 0 {
		return "", &driver.Refusal{Declaration: declarations[c.Method], Message: "the request's task token is empty"}
	}
	return string(token), nil
}

// ObserveAnswer is the answer's entry, with attempt copied from the delivery its token is
// bound to.
func (a *Adapter) ObserveAnswer(c driver.Call, d driver.Delivery) (driver.Observation, error) {
	o := driver.Observation{Declaration: declarations[c.Method]}
	delivered, ok := d.Entry.(core.MatchingPoll)
	if !ok {
		return o, fmt.Errorf("the delivery %v is not a Matching.poll", d.Entry)
	}
	var e model.Entry = core.WorkerRespondCompleted{Attempt: delivered.Attempt}
	if r, ok := c.Request.(*workflowservice.RespondActivityTaskFailedRequest); ok {
		e = core.WorkerRespondFailed{
			Retryable: !r.GetFailure().GetApplicationFailureInfo().GetNonRetryable(),
			Attempt:   delivered.Attempt,
		}
	}
	p, err := entryProto(e)
	if err != nil {
		return o, err
	}
	switch codes.Code(c.Code) {
	case codes.OK:
		o.Event = reach(p, accepted)
	case codes.NotFound:
		o.Event = reach(p, notFound)
	case codes.Unavailable:
		o.Retry = true
	default:
		o = unrepresentable(o, fmt.Sprintf("status %d (%s) is not in the answer status table", c.Code, c.Message))
	}
	return o, nil
}
