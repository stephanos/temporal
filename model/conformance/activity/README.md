# Activity conformance

This module binds the `Activity` Model ([`../../python/activity.py`](../../python/activity.py))
to the Temporal frontend through a hand-written adapter, and drives a local `testcore` cluster
through the Umpire driver (`hosts/go/driver`) with it. Nothing here is generated except `gen/`,
which is git-ignored and never committed. There is no realization file.

| File | What it holds |
| --- | --- |
| `adapter.go` | the `driver.Adapter` and `driver.Assigner`, and the `Fixture` each case derives its Start options and Model World from |
| `transport.go` | the `driver.Transport` over its own gRPC connection |
| `adapter_test.go` | the guard, the projection, the fixture's World, start and entry refusals, the unreachable endpoint, the wait timeout, the timeout timing check, and a scripted longest wait; no cluster |
| `activity_test.go` | the driven cases against a `testcore` cluster |

## Command

Run from the Temporal checkout, with the Umpire checkout beside it
([paired checkout](../../docs/paired-checkout.md)). Go always runs from this module with
`GOWORK=off`; the root `go.mod` does not name it. `mise -C` runs in the Umpire checkout, so
every path is absolute, and the tests run only after generation succeeds, never against a stale
`gen/`. Where builds go through a managed build launcher, run the whole command under it.

`make umpire-check-model-slice`, from the Temporal checkout, runs this command and requires a
`pass` record for every test on its list. A test added here is added to that list.

```sh
temporal=$(pwd -P) umpire=$(cd ../umpire && pwd -P)
mise -C "$umpire" exec -- cargo run -q --manifest-path "$umpire/Cargo.toml" -p umpire-cli -- \
  gen-go "$temporal/model/python/activity.py" \
  --out "$temporal/model/conformance/activity/gen/activity" \
  --module temporal.local/umpire/activity &&
  cd "$temporal/model/conformance/activity" &&
  GOWORK=off go test -json -tags test_dep -ldflags=-w -count=1 ./...
```

The `--module` path must be dotted: Go reads a path without a dot in its first element as a
standard-library path. `-ldflags=-w` skips DWARF, which the sandboxed macOS build needs because it
has no `dsymutil`; elsewhere it only makes the binary smaller. `go test -json` gives one pass
record per case, which the Make target checks.

## Identity

`Identity()` reports the generated Model's `IRHash` and `GeneratorVersion`, `RealizeVersion`
`temporal-activity-adapter/N`, and `RealizationHash`, the SHA-256 of that version string. Bump N
whenever the mapping below changes.

`ReviewedIRHash` pins the Model this mapping was reviewed against. `TestGuard` fails when the
generated Model's `IRHash` differs: review the field ids and this table, then update the constant.

## Field map

Namespace, `activity_id`, `run_id` and `task_token` are routing, not Model state. Each case uses
one unique value as both `activity_id` and task queue name: `Key` reads `activity_id` from client
requests and the task queue name from polls. An answer carries only its token, and the driver
routes it by the binding its token names.

| Temporal | Direction | Model |
| --- | --- | --- |
| `StartActivityExecution` | request | the World: `maximum_attempts` is `retry_policy.maximum_attempts`; `schedule_to_start`, `start_to_close`, `schedule_to_close` and `heartbeat_timeout` are the matching `*_timeout`, at `Fixture.Tick` per tick, absent when `None`. The Model World is the server's effective settings (`chasm/lib/activity/validator.go`): a zero timeout is unset and a negative one is refused; `schedule_to_close` supplies an unset `schedule_to_start` and `start_to_close` and caps them when set, and `start_to_close` caps `heartbeat_timeout`; a standalone activity has no run timeout, so without `schedule_to_close` the rest stay as set. The retry interval is fixed at `Fixture.RetryInterval` and not in the Model |
| `StartActivityExecution` | response | `started=true` and a non-empty `run_id`, else refused; the start is the World's single declared start |
| `DescribeActivityExecution` (`include_outcome`) | response | `info.status` and `info.run_state` give `phase` and `cancel_requested` (below); `info.attempt` is `attempt`. A non-OK Describe is refused |
| `PollActivityTaskQueue` | assign | `Matching.poll(attempt)`, with `attempt` from the response's `attempt`; an OK poll with an empty `task_token` is idle |
| `RespondActivityTaskCompleted` | answer | `Worker.respond_completed(attempt)`, `attempt` copied from the delivery |
| `RespondActivityTaskFailed` | answer | `Worker.respond_failed(retryable, attempt)`: `retryable` is `!failure.application_failure_info.non_retryable`, `attempt` copied from the delivery |
| `RequestCancelActivityExecution` | drive | `Caller.request_cancel` |

| `status` | `run_state` | `phase` | `cancel_requested` |
| --- | --- | --- | --- |
| `RUNNING` | `SCHEDULED` | `SCHEDULED` | false |
| `RUNNING` | `STARTED` | `STARTED` | false |
| `RUNNING` | `CANCEL_REQUESTED` | `STARTED` | true |
| `COMPLETED` | any | `COMPLETED` | false |
| `FAILED` | any | `FAILED` | false |
| `CANCELED` | any | `CANCELED` | false |
| `TIMED_OUT` | any | `TIMED_OUT` | false |

Any other pair is unrepresentable. The server cancels an activity with no running attempt at
once, so it shows a pending cancellation only while an attempt runs, as the Model does. A
Describe's event is a `Reach` with the projected `phase`, `attempt` and `cancel_requested` as
`match_fields` and `Deadline.tick` as its hidden policy, so the judge may explain a read by
deadline ticks taken since the last call. The budgets are not shown.

Request metadata that no Model field carries: every request's `identity` is the fixed
`umpire-activity-worker`; Start's and Cancel's `request_id` is a fresh UUID; Start's
`activity_type.name` is the fixed `umpire-activity`; the poll's `task_queue.kind` is `NORMAL`;
and a failure's `failure.message` is fixed text.

| Status | Answer | Cancel |
| --- | --- | --- |
| OK | accepted | accepted |
| `NOT_FOUND` | rejected `NOT_FOUND` | rejected `NOT_FOUND` |
| `FAILED_PRECONDITION` | unrepresentable | rejected `FAILED_PRECONDITION` |
| `UNAVAILABLE` | retried once | unrepresentable |
| any other | unrepresentable | unrepresentable |

`Worker.record_heartbeat`, `Worker.respond_canceled` and `Deadline.tick` have no request: the
adapter refuses them as plan entries.

## Cases

Each case is `driver.Open`, then a Describe that must be explained as `SCHEDULED/1`, then one
`Step` per plan entry, each followed by a Describe. Every Describe must be OK and judged as exactly
one explained event. A failure answer must likewise be one explained, accepted event whose
evidence is the planned entry, since `retryable` does not show in a `FAILED` read. Each case requires its counts, no finding, every Describe and delivering
poll naming the case's activity id and the run id Start returned, and an observe-only replay of
its calls (`driver.Observe`, with a fresh adapter) that skips none and gives one run with an equal
record, counts and finding.

| Case | Plan | Counts |
| --- | --- | --- |
| Complete | poll(1), respond_completed(1) | Accepted 1, Deliveries 1 |
| FailRetryable, FailNonRetryable | `maximum_attempts=1`: poll(1), respond_failed(retryable, 1), ending `FAILED/1` with retry state `MAXIMUM_ATTEMPTS_REACHED` or `NON_RETRYABLE_FAILURE` | Accepted 1, Deliveries 1 |
| RetryThenComplete | `maximum_attempts=2`: poll(1), respond_failed(true, 1), poll(2), respond_completed(2) | Accepted 2, Deliveries 2 |
| StaleCompletion | as RetryThenComplete, with respond_completed(1) after poll(2), answered `NOT_FOUND` | Accepted 2, Rejected 1, Deliveries 2 |
| CancelBeforeWorkerStart | request_cancel, ending `CANCELED/1` | Accepted 1 |
| CancelAfterCompletion | poll(1), respond_completed(1), request_cancel, answered `NOT_FOUND` | Accepted 1, Rejected 1, Deliveries 1 |
| IdlePoll | poll(1), respond_completed(1), then the namespace's long poll shortened to 3 s and poll(1), answered OK with an empty token | Accepted 1, Deliveries 1, Idle 1 |

### Timer Worlds

Each timer World has `maximum_attempts=1`. Its checking Describe must also show the effective
timeouts of its World. The test sleeps until the expected timeout is due: its deadline
after the poll, or after the Start in the World that never polls. It then sends a Describe at once and every
250 ms until the state changes. The changed read must be explained as `TIMED_OUT/1`, with the
expected `TimeoutFailureInfo.timeout_type`. Its `close_time` must be no earlier than the deadline
allows, to the millisecond: from `schedule_time` for the schedule timeouts, and from
`last_started_time` for the attempt timeouts. The hidden ticks that explain a read do not
measure time, so this check stops a timer that fires early from passing. The steps its witness
adds to the previous event's witness must include `Deadline.tick` with the matching `Expired`
fact and no other expiry. The delivery of a polling World is never answered, so `Session.Close`
reports `correlation:outstanding` at the poll; that is the expected end of the prefix, asserted
after the timeout read.

| Case | Tick | Request (ticks) | Model World (ticks) | Worker | Timeout |
| --- | --- | --- | --- | --- | --- |
| ScheduleToStartTimeout | 5 s | schedule_to_start 1, start_to_close 3 | the same | never polls | `SCHEDULE_TO_START` |
| StartToCloseTimeout | 1 s | start_to_close 1 | the same | polls at once, never answers | `START_TO_CLOSE` |
| HeartbeatTimeout | 1 s | heartbeat 1, start_to_close 3 | the same | polls at once, no heartbeat | `HEARTBEAT` |
| ScheduleToCloseTimeout | 5 s | schedule_to_close 2, start_to_close 3 | schedule_to_start 2, start_to_close 2, schedule_to_close 2 | polls at once, never answers | `SCHEDULE_TO_CLOSE` |

The bounds:

- **Ticks.** A timer that the Start arms runs while the checking Describe and the poll are
  sent, so those Worlds tick at 5 s, three orders of magnitude above calls that take
  milliseconds. A timer that the poll arms has nothing after it but the wait, so a 1 s tick
  suffices.
- **The wait.** A wait may outlast the deadline by 15 s, for the timer queue's delay under
  load, so it sends at most 61 Describes.
- **The judge's scope.** Each unchanged read keeps a frontier of states that ticks explain, and
  the default prefix of 1024 holds fewer than 61 of them. The timer Worlds judge with a
  prefix of 8192. `TestTimerReadBudget` scripts 61 unchanged reads and then the timeout: the
  default scope runs out of budget, and the timer scope explains it.
- **The wait timeout.** The test transport applies the bound to every call of the wait. A call
  sent or answered at or after the bound is the distinct wait-timeout run error, whether it was
  cut as a transport error or by a `DEADLINE_EXCEEDED` status. A `DEADLINE_EXCEEDED` before the
  bound is a separate transport failure. Neither is a status that the adapter would refuse as
  malformed. `TestWaitTimeout` covers each of these cases with no finding.

Two setup failures are run errors, not findings: `TestUnreachableEndpoint` opens a session against
a closed port, and `ProvisionFailure` provisions a namespace that already exists and requires
`NamespaceAlreadyExists`.

### Control and replay

`complete-instead-of-fail` runs the FailNonRetryable plan, its healthy baseline, over a test
transport that sends `RespondActivityTaskCompleted` with the failure answer's token and answers
the driver an OK failure response. Its first finding must be `unexplained`, at the Describe that
shows `COMPLETED`, with the same activity id and run id checks as a case; observe-only replay of its calls must report the same finding.

`ReplayWithoutServer` judges each case's and timer World's recorded `umpire.judge.v1.Run` again with
`judge.Replay` over the generated Model and requires no mismatch. It calls no server, and needs
the cases of the same test run.

## Not covered

These cases of the archived `umpire-check-model-slice` have no counterpart here.

| Deferred, with no task | Reason |
| --- | --- |
| the `sdk` variant of each case | here the driver is the worker; an SDK worker runs concurrently, so it fits only observe-only capture |
| live heartbeat (`Worker.record_heartbeat`) | the owner left live heartbeat calls out |
| `Worker.respond_canceled` | no listed case acknowledges a cancellation after a delivery; both cancel cases drive only `Caller.request_cancel` |

| Retired | Reason |
| --- | --- |
| ProvisionLifecycle | its check that the provisioned namespace is deleted is retired: `testcore.NewEnv` registers the namespace and cluster teardown removes the test store. ProvisionFailure covers setup errors |
| UnheldCancelScope | a Wasm host behaviour with no wire counterpart |
| HostRefusal | a Wasm host behaviour with no wire counterpart |
| the `empty` control | an artefact of the guest runner |
| the `wrong-result` control | it needs payload identity, which is out of scope |
| the 26 `TestTestpilotModelSlice/*` subtests | built on the guest, the runner and `activityrelations`, all [archived](../../archive/README.md) |
