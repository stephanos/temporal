package activity

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	activitypb "go.temporal.io/api/activity/v1"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/workflowservice/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/stretchr/testify/require"
	"github.com/temporalio/umpire/hosts/go/driver"
	judgev1 "github.com/temporalio/umpire/hosts/go/gen/umpire/judge/v1"
	"github.com/temporalio/umpire/hosts/go/model"

	core "temporal.local/umpire/activity/activity"
	"temporal.local/umpire/activity/activity/wire"
)

func TestGuard(t *testing.T) {
	require.Equal(t, ReviewedIRHash, core.IRHash,
		"the generated Model changed: review the field ids and README.md's field map, then update ReviewedIRHash")
}

func describe(status enumspb.ActivityExecutionStatus, run enumspb.PendingActivityState, attempt int32) driver.Call {
	return driver.Call{
		Method:   methodDescribe,
		Request:  &workflowservice.DescribeActivityExecutionRequest{Namespace: "ns", ActivityId: "key"},
		Response: &workflowservice.DescribeActivityExecutionResponse{Info: &activitypb.ActivityExecutionInfo{Status: status, RunState: run, Attempt: attempt}},
	}
}

// matches is the predicate of the state a Describe call shows.
func matches(t *testing.T, a *Adapter, c driver.Call) func(core.State) bool {
	t.Helper()
	o, err := a.Observe(c)
	require.NoError(t, err)
	r := o.Event.GetReach()
	require.NotNil(t, r, "a Describe shows a Reach")
	require.Nil(t, r.GetTarget())
	require.Empty(t, r.GetEvidence())
	tickID, err := wire.EntryToProto(core.DeadlineTick{})
	require.NoError(t, err)
	require.Equal(t, []uint32{tickID.GetActionId()}, r.GetHidden().GetActionIds())
	match, err := wire.CurrentFromProto(r.GetMatchFields())
	require.NoError(t, err)
	return match
}

func TestProjection(t *testing.T) {
	a := &Adapter{Namespace: "ns", Fixture: fixture(2)}
	w, err := a.Fixture.World()
	require.NoError(t, err)
	starts, err := core.Model{}.Starts(&w)
	require.NoError(t, err)
	require.Len(t, starts, 1)
	start := starts[0]
	require.Equal(t, core.PhaseScheduled, start.Phase)
	require.EqualValues(t, 1, start.Attempt)

	running := enumspb.ACTIVITY_EXECUTION_STATUS_RUNNING
	scheduled := enumspb.PENDING_ACTIVITY_STATE_SCHEDULED
	require.True(t, matches(t, a, describe(running, scheduled, 1))(start), "SCHEDULED/1 shows the start")
	require.False(t, matches(t, a, describe(running, enumspb.PENDING_ACTIVITY_STATE_STARTED, 1))(start), "the wrong phase")
	require.False(t, matches(t, a, describe(running, scheduled, 2))(start), "the right phase and the wrong attempt")

	started := core.State{Phase: core.PhaseStarted, Attempt: 1}
	pending := core.State{Phase: core.PhaseStarted, Attempt: 1, CancelRequested: true}
	showsStarted := matches(t, a, describe(running, enumspb.PENDING_ACTIVITY_STATE_STARTED, 1))
	showsPending := matches(t, a, describe(running, enumspb.PENDING_ACTIVITY_STATE_CANCEL_REQUESTED, 1))
	require.True(t, showsStarted(started))
	require.False(t, showsStarted(pending), "STARTED shows no pending cancellation")
	require.True(t, showsPending(pending))
	require.False(t, showsPending(started), "CANCEL_REQUESTED shows a pending cancellation")

	completed := core.State{Phase: core.PhaseCompleted, Attempt: 2}
	require.True(t, matches(t, a, describe(enumspb.ACTIVITY_EXECUTION_STATUS_COMPLETED, enumspb.PENDING_ACTIVITY_STATE_UNSPECIFIED, 2))(completed))
	require.False(t, matches(t, a, describe(enumspb.ACTIVITY_EXECUTION_STATUS_FAILED, enumspb.PENDING_ACTIVITY_STATE_UNSPECIFIED, 2))(completed))

	o, err := a.Observe(describe(running, enumspb.PENDING_ACTIVITY_STATE_PAUSED, 1))
	require.NoError(t, err)
	require.NotNil(t, o.Event.GetCandidates(), "a run state with no phase is unrepresentable")
	require.NotEmpty(t, o.Reason)

	failed := describe(running, scheduled, 1)
	failed.Response, failed.Code, failed.Message = nil, uint32(codes.NotFound), "not found"
	_, err = a.Observe(failed)
	var refusal *driver.Refusal
	require.ErrorAs(t, err, &refusal, "a non-OK Describe is refused, never an empty observation")
}

func TestStartRefusal(t *testing.T) {
	a := &Adapter{Namespace: "ns", Fixture: fixture(1)}
	start := a.Start("key")
	for _, r := range []*workflowservice.StartActivityExecutionResponse{
		{Started: false, RunId: "run"},
		{Started: true},
	} {
		start.Response = r
		_, err := a.Observe(start)
		var refusal *driver.Refusal
		require.ErrorAs(t, err, &refusal, "%v", r)
	}
	start.Response = &workflowservice.StartActivityExecutionResponse{Started: true, RunId: "run"}
	o, err := a.Observe(start)
	require.NoError(t, err)
	require.NotNil(t, o.Start)
}

func TestUnmappedEntries(t *testing.T) {
	a := &Adapter{Namespace: "ns", Fixture: fixture(1)}
	for _, e := range []model.Entry{core.WorkerRecordHeartbeat{Attempt: 1}, core.WorkerRespondCanceled{Attempt: 1}, core.DeadlineTick{}} {
		_, err := a.Request(e, "key")
		require.Error(t, err, "%v", e)
	}
}

func TestUnreachableEndpoint(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	address := l.Addr().String()
	require.NoError(t, l.Close())

	tr, err := Dial(address)
	require.NoError(t, err)
	defer func() { require.NoError(t, tr.Close()) }()
	a := &Adapter{Namespace: "ns", Fixture: fixture(1)}
	w, err := a.Fixture.World()
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	s, err := driver.Open(ctx, core.Model{}, wire.Codec{}, wire.WorldToProto(w), a, tr, "unreachable", driver.Options{})
	require.ErrorIs(t, err, context.DeadlineExceeded, "an unreachable endpoint is a run error")
	require.Nil(t, s)
}

// fake starts every activity, delivers attempt 1 to every poll, and answers each Describe with
// describe.
type fake struct {
	describe func(ctx context.Context, response proto.Message) (uint32, string, error)
}

func (f fake) Invoke(ctx context.Context, method string, _, response proto.Message) (uint32, string, error) {
	switch method {
	case methodStart:
		proto.Merge(response, &workflowservice.StartActivityExecutionResponse{Started: true, RunId: "run"})
		return 0, "", nil
	case methodPoll:
		proto.Merge(response, &workflowservice.PollActivityTaskQueueResponse{TaskToken: []byte("token"), Attempt: 1})
		return 0, "", nil
	case methodDescribe:
		return f.describe(ctx, response)
	}
	return 0, "", fmt.Errorf("%s: unexpected", method)
}

func shows(response proto.Message, status enumspb.ActivityExecutionStatus, run enumspb.PendingActivityState) {
	proto.Merge(response, &workflowservice.DescribeActivityExecutionResponse{Info: &activitypb.ActivityExecutionInfo{Status: status, RunState: run, Attempt: 1}})
}

func TestWaitTimeout(t *testing.T) {
	const bound = 100 * time.Millisecond
	cut := func(ctx context.Context, _ proto.Message) (uint32, string, error) {
		<-ctx.Done()
		return 0, "", fmt.Errorf("%s: %w", methodDescribe, ctx.Err())
	}
	for _, c := range []struct {
		name     string
		describe func(context.Context, proto.Message) (uint32, string, error)
		timeout  bool
	}{
		{"held to the bound, cut by the transport", cut, true},
		{"held to the bound, cut by the server", func(ctx context.Context, _ proto.Message) (uint32, string, error) {
			<-ctx.Done()
			return uint32(codes.DeadlineExceeded), "context deadline exceeded", nil
		}, true},
		{"answered OK after the bound", func(_ context.Context, response proto.Message) (uint32, string, error) {
			time.Sleep(2 * bound)
			shows(response, enumspb.ACTIVITY_EXECUTION_STATUS_RUNNING, enumspb.PENDING_ACTIVITY_STATE_SCHEDULED)
			return 0, "", nil
		}, true},
		{"DEADLINE_EXCEEDED before the bound", func(context.Context, proto.Message) (uint32, string, error) {
			return uint32(codes.DeadlineExceeded), "deadline exceeded early", nil
		}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := &Adapter{Namespace: "ns", Fixture: fixture(1)}
			w, err := a.Fixture.World()
			require.NoError(t, err)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			tr := &waiting{Transport: fake{describe: c.describe}}
			s, err := driver.Open(ctx, core.Model{}, wire.Codec{}, wire.WorldToProto(w), a, tr, "key", driver.Options{})
			require.NoError(t, err)
			tr.deadline = time.Now().Add(bound)
			_, err = s.Read(a.Reads("key")[0])
			require.Error(t, err, "a run error")
			require.Equal(t, c.timeout, errors.Is(err, errWaitTimeout), "%v", err)
			require.Nil(t, s.Result().Finding, "not a finding")
			require.Zero(t, s.Result().Counts.Reads, "the cut Describe is not judged")

			_, err = s.Read(a.Reads("key")[0])
			require.Error(t, err, "a broken session sends nothing more")
		})
	}
}

func TestFixtureWorld(t *testing.T) {
	some, none := model.Some[int64], model.None[int64]()
	world := func(scheduleToStart, startToClose, scheduleToClose, heartbeat model.Option[int64]) core.World {
		w, err := core.NewWorld(1, scheduleToStart, startToClose, scheduleToClose, heartbeat)
		require.NoError(t, err)
		return w
	}
	for _, c := range []struct {
		name      string
		requested [4]model.Option[int64]
		effective core.World
	}{
		{"start-to-close only", [4]model.Option[int64]{none, some(2), none, none}, world(none, some(2), none, none)},
		{"a zero timeout is unset", [4]model.Option[int64]{some(0), some(2), some(0), some(0)}, world(none, some(2), none, none)},
		{"start-to-close caps the heartbeat", [4]model.Option[int64]{none, some(2), none, some(3)}, world(none, some(2), none, some(2))},
		{"schedule-to-close supplies the unset", [4]model.Option[int64]{none, none, some(2), none}, world(some(2), some(2), some(2), none)},
		{"schedule-to-close caps the set", [4]model.Option[int64]{some(3), some(3), some(2), some(3)}, world(some(2), some(2), some(2), some(2))},
	} {
		f := fixture(1)
		f.ScheduleToStart, f.StartToClose, f.ScheduleToClose, f.HeartbeatTimeout = c.requested[0], c.requested[1], c.requested[2], c.requested[3]
		w, err := f.World()
		require.NoError(t, err, c.name)
		require.Equal(t, c.effective, w, c.name)
	}
	for name, requested := range map[string][4]model.Option[int64]{
		"neither closing timeout": {some(1), none, none, some(1)},
		"zero closing timeouts":   {none, some(0), some(0), none},
		"a negative timeout":      {none, some(2), none, some(-1)},
	} {
		f := fixture(1)
		f.ScheduleToStart, f.StartToClose, f.ScheduleToClose, f.HeartbeatTimeout = requested[0], requested[1], requested[2], requested[3]
		_, err := f.World()
		require.Error(t, err, name)
	}
}

func TestOnTime(t *testing.T) {
	w, err := core.NewWorld(1, model.Some[int64](2), model.Some[int64](2), model.Some[int64](2), model.Some[int64](1))
	require.NoError(t, err)
	scheduled := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	started := scheduled.Add(300 * time.Millisecond)
	info := func(closed time.Time) *activitypb.ActivityExecutionInfo {
		return &activitypb.ActivityExecutionInfo{
			ScheduleTime:    timestamppb.New(scheduled),
			LastStartedTime: timestamppb.New(started),
			CloseTime:       timestamppb.New(closed),
		}
	}
	for timeout, due := range map[enumspb.TimeoutType]time.Time{
		enumspb.TIMEOUT_TYPE_SCHEDULE_TO_START: scheduled.Add(2 * time.Second),
		enumspb.TIMEOUT_TYPE_SCHEDULE_TO_CLOSE: scheduled.Add(2 * time.Second),
		enumspb.TIMEOUT_TYPE_START_TO_CLOSE:    started.Add(2 * time.Second),
		enumspb.TIMEOUT_TYPE_HEARTBEAT:         started.Add(time.Second),
	} {
		require.NoError(t, onTime(info(due), timeout, w, time.Second), "%v at its deadline", timeout)
		require.NoError(t, onTime(info(due.Add(-time.Millisecond)), timeout, w, time.Second), "%v within the timestamps' precision", timeout)
		require.Error(t, onTime(info(due.Add(-2*time.Millisecond)), timeout, w, time.Second), "%v before its deadline", timeout)
		require.Error(t, onTime(info(due.Add(-500*time.Millisecond)), timeout, w, time.Second), "%v early", timeout)
	}
	require.Error(t, onTime(&activitypb.ActivityExecutionInfo{}, enumspb.TIMEOUT_TYPE_HEARTBEAT, w, time.Second), "no timestamps")
}

// TestTimerReadBudget scripts the longest wait the schedule-to-close World allows: timerReads
// unchanged reads, then the timeout. The default scope runs out of budget; timerScope does not.
func TestTimerReadBudget(t *testing.T) {
	f := timerFixture(time.Second, model.None[int64](), model.Some[int64](3), model.Some[int64](2), model.None[int64]())
	w, err := f.World()
	require.NoError(t, err)
	run := func(scope *judgev1.SearchScope) (*driver.Result, *judgev1.Explanation, *judgev1.Explanation) {
		reads := 0
		describe := func(_ context.Context, response proto.Message) (uint32, string, error) {
			reads++
			switch {
			case reads == 1:
				shows(response, enumspb.ACTIVITY_EXECUTION_STATUS_RUNNING, enumspb.PENDING_ACTIVITY_STATE_SCHEDULED)
			case reads <= 1+timerReads:
				shows(response, enumspb.ACTIVITY_EXECUTION_STATUS_RUNNING, enumspb.PENDING_ACTIVITY_STATE_STARTED)
			default:
				shows(response, enumspb.ACTIVITY_EXECUTION_STATUS_TIMED_OUT, enumspb.PENDING_ACTIVITY_STATE_UNSPECIFIED)
			}
			return 0, "", nil
		}
		a := &Adapter{Namespace: "ns", Fixture: f}
		s, err := driver.Open(context.Background(), core.Model{}, wire.Codec{}, wire.WorldToProto(w), a, fake{describe: describe}, "key", driver.Options{Scope: scope})
		require.NoError(t, err)
		_, err = s.Read(a.Reads("key")[0])
		require.NoError(t, err)
		_, err = s.Step(core.MatchingPoll{Attempt: 1})
		require.NoError(t, err)
		var before *judgev1.Explanation
		for range timerReads + 1 {
			if s.Stopped() {
				break
			}
			events := s.Result().Run.GetEvents()
			before = events[len(events)-1].GetResponse().GetExplained()
			_, err = s.Read(a.Reads("key")[0])
			require.NoError(t, err)
		}
		r := s.Result()
		if r.Finding != nil {
			return r, nil, nil
		}
		events := r.Run.GetEvents()
		return r, before, events[len(events)-1].GetResponse().GetExplained()
	}

	r, _, _ := run(nil)
	require.NotNil(t, r.Finding, "the default scope holds fewer unchanged reads")
	require.Equal(t, "refused:BUDGET", r.Finding.Kind, r.Finding.Message)

	r, before, after := run(timerScope)
	require.Nil(t, r.Finding)
	require.Equal(t, 2+timerReads, r.Counts.Reads)
	requireExpiry(t, before, after, core.TimeoutTypeScheduleToClose)
}
