package activity

import (
	"context"
	"fmt"
	"testing"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/api/workflowservice/v1"
	chasmactivity "go.temporal.io/server/chasm/lib/activity"
	"go.temporal.io/server/common/dynamicconfig"
	"go.temporal.io/server/common/namespace"
	"go.temporal.io/server/tests/testcore"

	"github.com/stretchr/testify/require"
	"github.com/temporalio/umpire/hosts/go/driver"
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

// live is one provisioned namespace on a testcore cluster, and a connection to its frontend.
type live struct {
	env *testcore.TestEnv
	ns  string
	tr  *Transport
}

// read sends the Describe and requires it OK, judged as exactly one explained event, and
// showing the turn's phase and attempt with no pending cancellation.
func read(t *testing.T, s *driver.Session[core.World, core.State], a *Adapter, key string, want turn) {
	t.Helper()
	events := len(s.Result().Run.GetEvents())
	at, err := s.Read(a.Reads(key)[0])
	require.NoError(t, err)
	r := s.Result()
	require.Nil(t, r.Finding, "the Describe is explained")
	require.Len(t, r.Run.GetEvents(), events+1, "the Describe is judged as one event")
	require.NotNil(t, r.Run.GetEvents()[events].GetResponse().GetExplained(), "the Describe's event is explained")
	c := r.Calls[at.Call]
	require.Zero(t, c.Code, "the Describe is OK: %s", c.Message)
	response := c.Response.(*workflowservice.DescribeActivityExecutionResponse)
	info := response.GetInfo()
	shown, ok := project(info)
	require.True(t, ok, "status %v run state %v", info.GetStatus(), info.GetRunState())
	require.Equal(t, core.State{Phase: want.phase, Attempt: want.attempt}, shown, "status %v run state %v", info.GetStatus(), info.GetRunState())
	if want.retry != enumspb.RETRY_STATE_UNSPECIFIED {
		require.Equal(t, want.retry, response.GetOutcome().GetRetryState())
	}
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
// each turn followed by a Describe. It requires the counts, no finding, and an observe-only
// replay of the calls that skips none.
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
		_, err := s.Step(step.entry)
		require.NoError(t, err, "%v", step.entry)
		require.False(t, s.Stopped(), "%v: %+v", step.entry, s.Result().Finding)
		read(t, s, a, key, step)
	}
	r := s.Close()
	t.Logf("%s: %d calls, counts %+v, %s", c.name, len(r.Calls), r.Counts, time.Since(began).Round(time.Millisecond))
	require.Nil(t, r.Finding)
	require.Equal(t, c.counts, r.Counts)
	corroborate(t, r, key)

	observed, err := driver.Observe(core.Model{}, wire.Codec{}, world, &Adapter{Namespace: l.ns, Fixture: c.fixture}, r.Calls, driver.Options{})
	require.NoError(t, err)
	require.Equal(t, driver.Skipped{}, observed.Skipped)
	require.Len(t, observed.Results, 1)
	require.Nil(t, observed.Results[0].Finding)
	return r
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
	l := &live{env: env, ns: testcore.RandomizeStr("umpire-activity")}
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
