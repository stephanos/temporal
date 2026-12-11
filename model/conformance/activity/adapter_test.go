package activity

import (
	"context"
	"fmt"
	"net"
	"testing"
	"time"

	activitypb "go.temporal.io/api/activity/v1"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/workflowservice/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"

	"github.com/stretchr/testify/require"
	"github.com/temporalio/umpire/hosts/go/driver"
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

// held starts every activity and holds every Describe in flight until its context ends, then
// fails it as the gRPC transport does, or with the DEADLINE_EXCEEDED status a server sends.
type held struct{ status bool }

func (h held) Invoke(ctx context.Context, method string, _, response proto.Message) (uint32, string, error) {
	switch method {
	case methodStart:
		proto.Merge(response, &workflowservice.StartActivityExecutionResponse{Started: true, RunId: "run"})
		return 0, "", nil
	case methodDescribe:
		<-ctx.Done()
		if h.status {
			return uint32(codes.DeadlineExceeded), "context deadline exceeded", nil
		}
		return 0, "", fmt.Errorf("%s: %w", method, ctx.Err())
	}
	return 0, "", fmt.Errorf("%s: unexpected", method)
}

func TestWaitTimeout(t *testing.T) {
	for _, h := range []held{{}, {status: true}} {
		a := &Adapter{Namespace: "ns", Fixture: fixture(1)}
		w, err := a.Fixture.World()
		require.NoError(t, err)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		tr := &waiting{Transport: h}
		s, err := driver.Open(ctx, core.Model{}, wire.Codec{}, wire.WorldToProto(w), a, tr, "key", driver.Options{})
		require.NoError(t, err)
		tr.deadline = time.Now().Add(100 * time.Millisecond)
		_, err = s.Read(a.Reads("key")[0])
		cancel()
		require.ErrorIs(t, err, errWaitTimeout, "status %t: a passed bound is a wait timeout", h.status)
		require.Nil(t, s.Result().Finding, "status %t: a wait timeout is not a finding", h.status)
		require.Zero(t, s.Result().Counts.Reads, "status %t: the cut Describe is not judged", h.status)
	}
}
