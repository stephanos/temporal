package activity

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	activitypb "go.temporal.io/api/activity/v1"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/api/workflowservice/v1"
	chasmactivity "go.temporal.io/server/chasm/lib/activity"
	"go.temporal.io/server/common/dynamicconfig"
	"go.temporal.io/server/common/namespace"
	"go.temporal.io/server/tests/testcore"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/stretchr/testify/require"
	"github.com/temporalio/umpire/hosts/go/driver"
	irv1 "github.com/temporalio/umpire/hosts/go/gen/umpire/ir/v1"
	judgev1 "github.com/temporalio/umpire/hosts/go/gen/umpire/judge/v1"
	"github.com/temporalio/umpire/hosts/go/judge"
	"github.com/temporalio/umpire/hosts/go/model"

	core "temporal.local/umpire/activity/activity"
	"temporal.local/umpire/activity/activity/wire"
)

// fixture is a case's policy: start_to_close is three ticks of a minute, so no deadline expires
// within a case, and a retry waits one second.
func fixture(maximumAttempts int64) Fixture {
	return Fixture{
		MaximumAttempts:  maximumAttempts,
		ScheduleToStart:  model.None[int64](),
		StartToClose:     model.Some[int64](3),
		ScheduleToClose:  model.None[int64](),
		HeartbeatTimeout: model.None[int64](),
		Tick:             time.Minute,
		RetryInterval:    time.Second,
	}
}

func scoped(ns string, value any) []dynamicconfig.ConstrainedValue {
	return []dynamicconfig.ConstrainedValue{{Constraints: dynamicconfig.Constraints{Namespace: ns}, Value: value}}
}

// provision registers the namespace ns and enables standalone activities in it. It returns
// the setup error instead of failing the test, so a namespace that cannot be provisioned is a
// run error, not a finding.
func provision(ctx context.Context, t *testing.T, env *testcore.TestEnv, ns string) error {
	_, err := env.RegisterNamespace(ctx, namespace.Name(ns), 1, enumspb.ARCHIVAL_STATE_DISABLED, "", "")
	if err != nil {
		return fmt.Errorf("provision namespace %s: %w", ns, err)
	}
	c := env.GetTestCluster()
	c.OverrideDynamicConfig(t, dynamicconfig.EnableChasm, scoped(ns, true))
	c.OverrideDynamicConfig(t, chasmactivity.Enabled, scoped(ns, true))
	return nil
}

// turn is one plan entry and the phase and attempt the Describe after it must show.
type turn struct {
	entry   model.Entry
	phase   core.Phase
	attempt int64
	// retry is the closed outcome's retry state; unspecified is not checked.
	retry enumspb.RetryState
	// before runs ahead of the entry.
	before func(t *testing.T)
}

type activityCase struct {
	name    string
	fixture Fixture
	turns   []turn
	counts  driver.Counts
}

// live is one provisioned namespace on a testcore cluster, a connection to its frontend, and
// the run record of each healthy case driven on it.
type live struct {
	env  *testcore.TestEnv
	ns   string
	tr   *Transport
	runs map[string]*judgev1.Run
}

// completeInsteadOfFail is the control's transport: it sends the completion with a failure
// answer's token and answers the driver an OK failure response, so the Model is told the
// attempt failed while the server completed it.
type completeInsteadOfFail struct{ driver.Transport }

func (c completeInsteadOfFail) Invoke(ctx context.Context, method string, request, response proto.Message) (uint32, string, error) {
	if method != methodFailed {
		return c.Transport.Invoke(ctx, method, request, response)
	}
	failed, ok := request.(*workflowservice.RespondActivityTaskFailedRequest)
	if !ok {
		return 0, "", fmt.Errorf("%s: unexpected request %T", method, request)
	}
	return c.Transport.Invoke(ctx, methodCompleted, &workflowservice.RespondActivityTaskCompletedRequest{
		Namespace: failed.GetNamespace(),
		TaskToken: failed.GetTaskToken(),
		Identity:  failed.GetIdentity(),
	}, &workflowservice.RespondActivityTaskCompletedResponse{})
}

// observeOnly replays r's calls through driver.Observe with a fresh adapter and requires the
// one run it opens to equal r, with no call skipped.
func (l *live) observeOnly(t *testing.T, f Fixture, world *irv1.WorldBinding, r *driver.Result) {
	t.Helper()
	observed, err := driver.Observe(core.Model{}, wire.Codec{}, world, &Adapter{Namespace: l.ns, Fixture: f}, r.Calls, driver.Options{})
	require.NoError(t, err)
	require.Equal(t, driver.Skipped{}, observed.Skipped)
	require.Len(t, observed.Results, 1)
	o := observed.Results[0]
	require.True(t, proto.Equal(r.Run, o.Run), "driven: %v observed: %v", r.Run, o.Run)
	require.Equal(t, r.Counts, o.Counts)
	require.Equal(t, r.Finding, o.Finding)
}

// described sends the Describe and requires it OK and judged as exactly one explained event.
// It returns the response, the state it shows and the event's witness.
func described(t *testing.T, s *driver.Session[core.World, core.State], a *Adapter, key string) (*workflowservice.DescribeActivityExecutionResponse, core.State, *judgev1.Explanation) {
	t.Helper()
	events := len(s.Result().Run.GetEvents())
	at, err := s.Read(a.Reads(key)[0])
	require.NoError(t, err)
	r := s.Result()
	require.Nil(t, r.Finding, "the Describe is explained")
	require.Len(t, r.Run.GetEvents(), events+1, "the Describe is judged as one event")
	witness := r.Run.GetEvents()[events].GetResponse().GetExplained()
	require.NotNil(t, witness, "the Describe's event is explained")
	c := r.Calls[at.Call]
	require.Zero(t, c.Code, "the Describe is OK: %s", c.Message)
	response := c.Response.(*workflowservice.DescribeActivityExecutionResponse)
	info := response.GetInfo()
	shown, ok := project(info)
	require.True(t, ok, "status %v run state %v", info.GetStatus(), info.GetRunState())
	return response, shown, witness
}

// read sends the Describe and requires it OK, judged as exactly one explained event, and
// showing the turn's phase and attempt with no pending cancellation.
func read(t *testing.T, s *driver.Session[core.World, core.State], a *Adapter, key string, want turn) *workflowservice.DescribeActivityExecutionResponse {
	t.Helper()
	response, shown, _ := described(t, s, a, key)
	info := response.GetInfo()
	require.Equal(t, core.State{Phase: want.phase, Attempt: want.attempt}, shown, "status %v run state %v", info.GetStatus(), info.GetRunState())
	if want.retry != enumspb.RETRY_STATE_UNSPECIFIED {
		require.Equal(t, want.retry, response.GetOutcome().GetRetryState())
	}
	return response
}

// propose takes e's turn. A failure answer must be judged as one explained event whose
// evidence is e, accepted: a retryable and a non-retryable failure can both end in FAILED, so
// the Describe after it does not tell them apart.
func propose(t *testing.T, s *driver.Session[core.World, core.State], e model.Entry) {
	t.Helper()
	events := len(s.Result().Run.GetEvents())
	_, err := s.Step(e)
	require.NoError(t, err, "%v", e)
	require.False(t, s.Stopped(), "%v: %+v", e, s.Result().Finding)
	if _, ok := e.(core.WorkerRespondFailed); !ok {
		return
	}
	run := s.Result().Run
	require.Len(t, run.GetEvents(), events+1, "%v: the answer is judged as one event", e)
	answer := run.GetEvents()[events]
	require.NotNil(t, answer.GetResponse().GetExplained(), "%v: the answer's event is explained", e)
	evidence := answer.GetReach().GetEvidence()
	require.Len(t, evidence, 1, "%v", e)
	planned, err := entryProto(e)
	require.NoError(t, err)
	require.True(t, proto.Equal(planned, evidence[0].GetEntry()), "planned %v, evidence %v", planned, evidence[0].GetEntry())
	require.True(t, proto.Equal(accepted, evidence[0].GetOutcome()), "%v: %v", e, evidence[0].GetOutcome())
}

// corroborate requires every Describe and every delivering poll of r to name the case's
// activity id and the run id its Start returned.
func corroborate(t *testing.T, r *driver.Result, key string) {
	t.Helper()
	run := r.Calls[0].Response.(*workflowservice.StartActivityExecutionResponse).GetRunId()
	for i, c := range r.Calls {
		switch response := c.Response.(type) {
		case *workflowservice.DescribeActivityExecutionResponse:
			require.Equal(t, run, response.GetRunId(), "call %d", i)
			require.Equal(t, run, response.GetInfo().GetRunId(), "call %d", i)
			require.Equal(t, key, response.GetInfo().GetActivityId(), "call %d", i)
		case *workflowservice.PollActivityTaskQueueResponse:
			if len(response.GetTaskToken()) == 0 {
				continue
			}
			require.Equal(t, run, response.GetActivityRunId(), "call %d", i)
			require.Equal(t, key, response.GetActivityId(), "call %d", i)
		}
	}
}

// drive runs c through a Session: Open, a checking Describe explained as SCHEDULED/1, then
// each turn followed by a Describe. It requires the counts, no finding, and an equal
// observe-only replay, and records the run.
func (l *live) drive(t *testing.T, c activityCase) *driver.Result {
	key := testcore.RandomizeStr("umpire-activity")
	a := &Adapter{Namespace: l.ns, Fixture: c.fixture}
	w, err := c.fixture.World()
	require.NoError(t, err)
	world := wire.WorldToProto(w)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	began := time.Now()
	s, err := driver.Open(ctx, core.Model{}, wire.Codec{}, world, a, l.tr, key, driver.Options{})
	require.NoError(t, err)
	read(t, s, a, key, turn{phase: core.PhaseScheduled, attempt: 1})
	for _, step := range c.turns {
		if step.before != nil {
			step.before(t)
		}
		propose(t, s, step.entry)
		read(t, s, a, key, step)
	}
	r := s.Close()
	t.Logf("%s: %d calls, counts %+v, %s", c.name, len(r.Calls), r.Counts, time.Since(began).Round(time.Millisecond))
	require.Nil(t, r.Finding)
	require.Equal(t, c.counts, r.Counts)
	corroborate(t, r, key)

	l.observeOnly(t, c.fixture, world, r)
	l.runs[c.name] = r.Run
	return r
}

// control drives a non-retryable failure through completeInsteadOfFail. The turns up to the
// answer are explained; the Describe after it shows COMPLETED, which the Model cannot explain.
func (l *live) control(t *testing.T) {
	key := testcore.RandomizeStr("umpire-activity")
	f := fixture(1)
	a := &Adapter{Namespace: l.ns, Fixture: f}
	w, err := f.World()
	require.NoError(t, err)
	world := wire.WorldToProto(w)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	s, err := driver.Open(ctx, core.Model{}, wire.Codec{}, world, a, completeInsteadOfFail{l.tr}, key, driver.Options{})
	require.NoError(t, err)
	read(t, s, a, key, turn{phase: core.PhaseScheduled, attempt: 1})
	propose(t, s, poll1)
	read(t, s, a, key, turn{phase: core.PhaseStarted, attempt: 1})
	propose(t, s, core.WorkerRespondFailed{Retryable: false, Attempt: 1})
	at, err := s.Read(a.Reads(key)[0])
	require.NoError(t, err)
	r := s.Close()
	corroborate(t, r, key)

	require.NotNil(t, r.Finding, "the control survived")
	require.Equal(t, "unexplained", r.Finding.Kind, r.Finding.Message)
	require.Equal(t, at.Call, r.Finding.Call, r.Finding.Message)
	require.Equal(t, declarations[methodDescribe], r.Finding.Declaration)
	shown := r.Calls[at.Call].Response.(*workflowservice.DescribeActivityExecutionResponse).GetInfo()
	require.Equal(t, enumspb.ACTIVITY_EXECUTION_STATUS_COMPLETED, shown.GetStatus())
	l.observeOnly(t, f, world, r)
}

// errWaitTimeout is a wait for a timer that outlived its bound: a run error, never a finding.
var errWaitTimeout = errors.New("wait timeout")

// waiting is the timer Worlds' test transport. Once a wait deadline is set, it bounds every
// call by it: a call sent or answered at or after the deadline is errWaitTimeout, and a
// DEADLINE_EXCEEDED status before it is a distinct transport failure. It never answers
// DEADLINE_EXCEEDED, which the adapter would refuse, so the driver would report a malformed
// finding.
type waiting struct {
	driver.Transport
	deadline time.Time
}

func (w *waiting) Invoke(ctx context.Context, method string, request, response proto.Message) (uint32, string, error) {
	if w.deadline.IsZero() {
		return w.Transport.Invoke(ctx, method, request, response)
	}
	if !time.Now().Before(w.deadline) {
		return 0, "", fmt.Errorf("%s at %s: %w", method, w.deadline.Format(time.RFC3339Nano), errWaitTimeout)
	}
	bounded, cancel := context.WithDeadline(ctx, w.deadline)
	defer cancel()
	code, message, err := w.Transport.Invoke(bounded, method, request, response)
	switch {
	case !time.Now().Before(w.deadline):
		return 0, "", fmt.Errorf("%s at %s: %w", method, w.deadline.Format(time.RFC3339Nano), errWaitTimeout)
	case codes.Code(code) == codes.DeadlineExceeded:
		return 0, "", fmt.Errorf("%s: DEADLINE_EXCEEDED before the wait deadline: %s", method, message)
	}
	return code, message, err
}

// timerTick is the wall time of one Deadline.tick in a timer World whose timer the poll arms:
// nothing but the wait runs after it.
const timerTick = time.Second

// setupTick is the wall time of one Deadline.tick in a timer World whose timer the Start arms,
// so that the checking Describe and the poll, which take milliseconds, run well before it fires.
const setupTick = 5 * time.Second

// timerSlack is how long a wait may outlast the timer's deadline before it is a wait timeout:
// the timer queue's delay under load, with room to spare.
const timerSlack = 15 * time.Second

// timerPace is the pause between the Describes of a wait, which starts at the deadline.
const timerPace = 250 * time.Millisecond

// timerReads bounds the Describes of a wait: one at the deadline and one per pace after it.
const timerReads = int(timerSlack/timerPace) + 1

// timerScope is the judge's scope for a timer World. Each unchanged read keeps a frontier of
// tick-explained states, so the default prefix of 1024 holds fewer than timerReads of them.
var timerScope = &judgev1.SearchScope{Depth: 64, Work: 65536, Prefix: 8192}

// timerCase is a World whose one deadline expires: the request's options, the World the
// server makes of them, whether the worker polls at once, and the timeout that must fire.
type timerCase struct {
	name      string
	fixture   Fixture
	effective core.World
	poll      bool
	timeout   enumspb.TimeoutType
	expired   core.TimeoutType
}

func timerFixture(tick time.Duration, scheduleToStart, startToClose, scheduleToClose, heartbeat model.Option[int64]) Fixture {
	return Fixture{
		MaximumAttempts:  1,
		ScheduleToStart:  scheduleToStart,
		StartToClose:     startToClose,
		ScheduleToClose:  scheduleToClose,
		HeartbeatTimeout: heartbeat,
		Tick:             tick,
		RetryInterval:    time.Second,
	}
}

// shownWorld is the World of the effective settings a Describe shows, in ticks; an unset
// timeout is absent, and a negative one fails.
func shownWorld(t *testing.T, info *activitypb.ActivityExecutionInfo, tick time.Duration) core.World {
	t.Helper()
	ticks := func(d *durationpb.Duration) model.Option[int64] {
		require.GreaterOrEqual(t, d.AsDuration(), time.Duration(0), "a timeout is not negative")
		if d.AsDuration() == 0 {
			return model.None[int64]()
		}
		require.Zero(t, d.AsDuration()%tick, "%v is a whole number of ticks", d.AsDuration())
		return model.Some(int64(d.AsDuration() / tick))
	}
	w, err := core.NewWorld(int64(info.GetRetryPolicy().GetMaximumAttempts()),
		ticks(info.GetScheduleToStartTimeout()), ticks(info.GetStartToCloseTimeout()),
		ticks(info.GetScheduleToCloseTimeout()), ticks(info.GetHeartbeatTimeout()))
	require.NoError(t, err)
	return w
}

// deadline is when timeout expires, in ticks of w, and the start time it counts from: the
// schedule timeouts from the schedule time, the attempt timeouts from the attempt's start (no
// heartbeat is ever sent).
func deadline(info *activitypb.ActivityExecutionInfo, timeout enumspb.TimeoutType, w core.World) (*timestamppb.Timestamp, model.Option[int64]) {
	switch timeout {
	case enumspb.TIMEOUT_TYPE_SCHEDULE_TO_START:
		return info.GetScheduleTime(), w.ScheduleToStart
	case enumspb.TIMEOUT_TYPE_SCHEDULE_TO_CLOSE:
		return info.GetScheduleTime(), w.ScheduleToClose
	case enumspb.TIMEOUT_TYPE_HEARTBEAT:
		return info.GetLastStartedTime(), w.HeartbeatTimeout
	}
	return info.GetLastStartedTime(), w.StartToClose
}

// onTime is nil when a closed activity timed out no earlier than its timeout's deadline allows.
// The server's timestamps are kept to the millisecond.
func onTime(info *activitypb.ActivityExecutionInfo, timeout enumspb.TimeoutType, w core.World, tick time.Duration) error {
	from, ticks := deadline(info, timeout, w)
	n, ok := ticks.Get()
	switch {
	case !ok:
		return fmt.Errorf("the World sets no %v timeout", timeout)
	case from == nil || info.GetCloseTime() == nil:
		return fmt.Errorf("%v: no start time %v or close time %v", timeout, from, info.GetCloseTime())
	}
	due := from.AsTime().Add(time.Duration(n) * tick)
	if closed := info.GetCloseTime().AsTime(); closed.Before(due.Add(-time.Millisecond)) {
		return fmt.Errorf("%v: closed at %s, %s before its deadline %s", timeout, closed, due.Sub(closed), due)
	}
	return nil
}

// timer drives c to its timeout: Open, a checking Describe explained as SCHEDULED/1 that shows
// the effective World, the poll when the World has one, then a Describe at c's timeout's
// deadline and every timerPace after it until the state changes. The changed read must be
// explained as TIMED_OUT/1 with c's timeout type, closed no earlier than the timeout allows,
// and the steps its witness adds must include Deadline.tick with c's Expired fact and no other
// expiry. A poll's delivery is never answered, so Close reports it outstanding.
func (l *live) timer(t *testing.T, c timerCase) {
	key := testcore.RandomizeStr("umpire-activity")
	a := &Adapter{Namespace: l.ns, Fixture: c.fixture}
	w, err := c.fixture.World()
	require.NoError(t, err)
	require.Equal(t, c.effective, w, "the fixture's World")
	world := wire.WorldToProto(w)
	tr := &waiting{Transport: l.tr}
	_, timeout := deadline(nil, c.timeout, w)
	ticks, ok := timeout.Get()
	require.True(t, ok, "the World sets the %v timeout", c.timeout)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second+time.Duration(ticks)*c.fixture.Tick+timerSlack)
	defer cancel()

	began := time.Now()
	s, err := driver.Open(ctx, core.Model{}, wire.Codec{}, world, a, tr, key, driver.Options{Scope: timerScope})
	require.NoError(t, err)
	checked := read(t, s, a, key, turn{phase: core.PhaseScheduled, attempt: 1})
	require.Equal(t, w, shownWorld(t, checked.GetInfo(), c.fixture.Tick), "the server's effective settings")
	armed, delivery := core.State{Phase: core.PhaseScheduled, Attempt: 1}, -1
	armedAt := began
	if c.poll {
		armedAt = time.Now()
		at, err := s.Step(poll1)
		require.NoError(t, err)
		require.False(t, s.Stopped(), "%+v", s.Result().Finding)
		armed, delivery = core.State{Phase: core.PhaseStarted, Attempt: 1}, at.Call
	}
	t.Logf("%s: setup took %s", c.name, time.Since(began).Round(time.Millisecond))

	due := armedAt.Add(time.Duration(ticks) * c.fixture.Tick)
	tr.deadline = due.Add(timerSlack)
	time.Sleep(time.Until(due))
	var (
		response *workflowservice.DescribeActivityExecutionResponse
		shown    core.State
		before   *judgev1.Explanation
		after    *judgev1.Explanation
	)
	for reads := 1; ; reads++ {
		require.LessOrEqual(t, reads, timerReads, "the wait's reads")
		events := s.Result().Run.GetEvents()
		before = events[len(events)-1].GetResponse().GetExplained()
		response, shown, after = described(t, s, a, key)
		if shown != armed {
			t.Logf("%s: the state changed %s after the deadline, at read %d", c.name, time.Since(due).Round(time.Millisecond), reads)
			break
		}
		time.Sleep(min(timerPace, time.Until(tr.deadline)))
	}
	require.Equal(t, core.State{Phase: core.PhaseTimedOut, Attempt: 1}, shown)
	failure := response.GetOutcome().GetFailure()
	require.Equal(t, c.timeout, failure.GetTimeoutFailureInfo().GetTimeoutType(), "%v", failure)
	require.NoError(t, onTime(response.GetInfo(), c.timeout, w, c.fixture.Tick))
	requireExpiry(t, before, after, c.expired)

	r := s.Close()
	t.Logf("%s: %d calls, counts %+v, %s", c.name, len(r.Calls), r.Counts, time.Since(began).Round(time.Millisecond))
	if delivery < 0 {
		require.Nil(t, r.Finding)
	} else {
		require.NotNil(t, r.Finding)
		require.Equal(t, "correlation:outstanding", r.Finding.Kind, r.Finding.Message)
		require.Equal(t, delivery, r.Finding.Call, r.Finding.Message)
		require.Equal(t, 1, r.Counts.Outstanding)
	}
	corroborate(t, r, key)
	l.runs[c.name] = r.Run
}

// requireExpiry requires after's witness to extend before's by steps whose one expiry is
// Deadline.tick with the Expired fact of expired.
func requireExpiry(t *testing.T, before, after *judgev1.Explanation, expired core.TimeoutType) {
	t.Helper()
	require.NotNil(t, before)
	require.NotNil(t, after)
	require.GreaterOrEqual(t, len(after.GetSteps()), len(before.GetSteps()))
	require.Equal(t, before.GetSteps(), after.GetSteps()[:len(before.GetSteps())], "the witness extends the previous one")
	require.Equal(t, before.GetFacts(), after.GetFacts()[:len(before.GetFacts())], "the witness extends the previous one")
	added, facts := after.GetSteps()[len(before.GetSteps()):], after.GetFacts()[len(before.GetFacts()):]
	var expiries []string
	for i, step := range added {
		if facts[i] != model.FactsText(nil) {
			expiries = append(expiries, step+" "+facts[i])
		}
	}
	want := core.DeadlineTick{}.String() + " " + model.FactsText([]model.Fact{core.ExpiredFact{Timeout: expired}})
	require.Equal(t, []string{want}, expiries, "the new steps %v", added)
}

var (
	poll1         = core.MatchingPoll{Attempt: 1}
	poll2         = core.MatchingPoll{Attempt: 2}
	completed1    = core.WorkerRespondCompleted{Attempt: 1}
	completed2    = core.WorkerRespondCompleted{Attempt: 2}
	requestCancel = core.CallerRequestCancel{}
)

func TestActivity(t *testing.T) {
	env := testcore.NewEnv(t)
	l := &live{env: env, ns: testcore.RandomizeStr("umpire-activity"), runs: map[string]*judgev1.Run{}}
	ctx, done := context.WithTimeout(context.Background(), 30*time.Second)
	defer done()
	require.NoError(t, provision(ctx, t, env, l.ns))
	tr, err := Dial(env.FrontendGRPCAddress())
	require.NoError(t, err)
	defer func() { require.NoError(t, tr.Close()) }()
	l.tr = tr

	cases := []activityCase{
		{
			name:    "Complete",
			fixture: fixture(1),
			turns: []turn{
				{entry: poll1, phase: core.PhaseStarted, attempt: 1},
				{entry: completed1, phase: core.PhaseCompleted, attempt: 1},
			},
			counts: driver.Counts{Accepted: 1, Deliveries: 1, Reads: 3},
		},
		{
			name:    "FailRetryable",
			fixture: fixture(1),
			turns: []turn{
				{entry: poll1, phase: core.PhaseStarted, attempt: 1},
				{entry: core.WorkerRespondFailed{Retryable: true, Attempt: 1}, phase: core.PhaseFailed, attempt: 1, retry: enumspb.RETRY_STATE_MAXIMUM_ATTEMPTS_REACHED},
			},
			counts: driver.Counts{Accepted: 1, Deliveries: 1, Reads: 3},
		},
		{
			name:    "FailNonRetryable",
			fixture: fixture(1),
			turns: []turn{
				{entry: poll1, phase: core.PhaseStarted, attempt: 1},
				{entry: core.WorkerRespondFailed{Retryable: false, Attempt: 1}, phase: core.PhaseFailed, attempt: 1, retry: enumspb.RETRY_STATE_NON_RETRYABLE_FAILURE},
			},
			counts: driver.Counts{Accepted: 1, Deliveries: 1, Reads: 3},
		},
		{
			// The second poll long-polls through the one-second retry backoff.
			name:    "RetryThenComplete",
			fixture: fixture(2),
			turns: []turn{
				{entry: poll1, phase: core.PhaseStarted, attempt: 1},
				{entry: core.WorkerRespondFailed{Retryable: true, Attempt: 1}, phase: core.PhaseScheduled, attempt: 2},
				{entry: poll2, phase: core.PhaseStarted, attempt: 2},
				{entry: completed2, phase: core.PhaseCompleted, attempt: 2},
			},
			counts: driver.Counts{Accepted: 2, Deliveries: 2, Reads: 5},
		},
		{
			// A completion from attempt 1 while attempt 2 is live is NOT_FOUND.
			name:    "StaleCompletion",
			fixture: fixture(2),
			turns: []turn{
				{entry: poll1, phase: core.PhaseStarted, attempt: 1},
				{entry: core.WorkerRespondFailed{Retryable: true, Attempt: 1}, phase: core.PhaseScheduled, attempt: 2},
				{entry: poll2, phase: core.PhaseStarted, attempt: 2},
				{entry: completed1, phase: core.PhaseStarted, attempt: 2},
				{entry: completed2, phase: core.PhaseCompleted, attempt: 2},
			},
			counts: driver.Counts{Accepted: 2, Rejected: 1, Deliveries: 2, Reads: 6},
		},
		{
			name:    "CancelBeforeWorkerStart",
			fixture: fixture(1),
			turns: []turn{
				{entry: requestCancel, phase: core.PhaseCanceled, attempt: 1},
			},
			counts: driver.Counts{Accepted: 1, Reads: 2},
		},
		{
			name:    "CancelAfterCompletion",
			fixture: fixture(1),
			turns: []turn{
				{entry: poll1, phase: core.PhaseStarted, attempt: 1},
				{entry: completed1, phase: core.PhaseCompleted, attempt: 1},
				{entry: requestCancel, phase: core.PhaseCompleted, attempt: 1},
			},
			counts: driver.Counts{Accepted: 1, Rejected: 1, Deliveries: 1, Reads: 4},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { l.drive(t, c) })
	}

	t.Run("IdlePoll", func(t *testing.T) {
		// A short long poll, so that a poll after completion answers OK without a token.
		shorten := func(t *testing.T) {
			env.GetTestCluster().OverrideDynamicConfig(t, dynamicconfig.MatchingLongPollExpirationInterval, scoped(l.ns, 3*time.Second))
		}
		r := l.drive(t, activityCase{
			name:    "IdlePoll",
			fixture: fixture(1),
			turns: []turn{
				{entry: poll1, phase: core.PhaseStarted, attempt: 1},
				{entry: completed1, phase: core.PhaseCompleted, attempt: 1},
				{entry: poll1, phase: core.PhaseCompleted, attempt: 1, before: shorten},
			},
			counts: driver.Counts{Accepted: 1, Idle: 1, Deliveries: 1, Reads: 4},
		})
		idle := r.Calls[len(r.Calls)-2]
		require.Equal(t, methodPoll, idle.Method)
		require.Zero(t, idle.Code)
		require.Empty(t, idle.Response.(*workflowservice.PollActivityTaskQueueResponse).GetTaskToken())
	})

	t.Run("complete-instead-of-fail", l.control)

	some, none := model.Some[int64], model.None[int64]()
	effective := func(scheduleToStart, startToClose, scheduleToClose, heartbeat model.Option[int64]) core.World {
		w, err := core.NewWorld(1, scheduleToStart, startToClose, scheduleToClose, heartbeat)
		require.NoError(t, err)
		return w
	}
	timers := []timerCase{
		{
			name:      "ScheduleToStartTimeout",
			fixture:   timerFixture(setupTick, some(1), some(3), none, none),
			effective: effective(some(1), some(3), none, none),
			timeout:   enumspb.TIMEOUT_TYPE_SCHEDULE_TO_START,
			expired:   core.TimeoutTypeScheduleToStart,
		},
		{
			name:      "StartToCloseTimeout",
			fixture:   timerFixture(timerTick, none, some(1), none, none),
			effective: effective(none, some(1), none, none),
			poll:      true,
			timeout:   enumspb.TIMEOUT_TYPE_START_TO_CLOSE,
			expired:   core.TimeoutTypeStartToClose,
		},
		{
			name:      "HeartbeatTimeout",
			fixture:   timerFixture(timerTick, none, some(3), none, some(1)),
			effective: effective(none, some(3), none, some(1)),
			poll:      true,
			timeout:   enumspb.TIMEOUT_TYPE_HEARTBEAT,
			expired:   core.TimeoutTypeHeartbeat,
		},
		{
			// Schedule-to-close supplies schedule-to-start and caps start-to-close.
			name:      "ScheduleToCloseTimeout",
			fixture:   timerFixture(setupTick, none, some(3), some(2), none),
			effective: effective(some(2), some(2), some(2), none),
			poll:      true,
			timeout:   enumspb.TIMEOUT_TYPE_SCHEDULE_TO_CLOSE,
			expired:   core.TimeoutTypeScheduleToClose,
		},
	}
	for _, c := range timers {
		t.Run(c.name, func(t *testing.T) { l.timer(t, c) })
	}

	// Each healthy run's record is judged again from itself, with no call to the cluster.
	t.Run("ReplayWithoutServer", func(t *testing.T) {
		require.Len(t, l.runs, len(cases)+1+len(timers), "every case, IdlePoll and every timer World recorded its run")
		for name, run := range l.runs {
			require.NotEmpty(t, run.GetEvents(), name)
			require.Empty(t, judge.Replay(core.Model{}, wire.Codec{}, run), name)
		}
	})

	t.Run("ProvisionFailure", func(t *testing.T) {
		// The namespace testcore registered for this test exists already.
		ctx, done := context.WithTimeout(context.Background(), 30*time.Second)
		defer done()
		err := provision(ctx, t, env, env.Namespace().String())
		var exists *serviceerror.NamespaceAlreadyExists
		require.ErrorAs(t, err, &exists)
		t.Logf("run error: %v", err)
	})
}
