# Activity conformance

This module binds the `Activity` Model ([`../../python/activity.py`](../../python/activity.py))
to the Temporal frontend through a hand-written adapter, and drives a local `testcore` cluster
through the Umpire driver (`hosts/go/driver`) with it. Nothing here is generated except `gen/`,
which is git-ignored and never committed. There is no realization file.

| File | What it holds |
| --- | --- |
| `adapter.go` | the `driver.Adapter` and `driver.Assigner`, and the `Fixture` each case derives its Start options and Model World from |
| `transport.go` | the `driver.Transport` over its own gRPC connection |
| `adapter_test.go` | the guard, the projection, start and entry refusals, and the unreachable endpoint; no cluster |
| `activity_test.go` | the driven cases against a `testcore` cluster |

## Command

Run from the Temporal checkout, with the Umpire checkout beside it
([paired checkout](../../docs/paired-checkout.md)). Go always runs from this module with
`GOWORK=off`; the root `go.mod` does not name it.

```sh
mise -C ../umpire exec -- cargo run -q --manifest-path ../umpire/Cargo.toml -p umpire-cli -- \
  gen-go model/python/activity.py --out model/conformance/activity/gen/activity \
  --module temporal.local/umpire/activity
(cd model/conformance/activity && \
  GOWORK=off go test -json -tags test_dep -ldflags=-w -count=1 ./...)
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
| `StartActivityExecution` | request | the World: `maximum_attempts` is `retry_policy.maximum_attempts`; `schedule_to_start`, `start_to_close`, `schedule_to_close` and `heartbeat_timeout` are the matching `*_timeout`, at `Fixture.Tick` per tick, absent when `None`. The retry interval is fixed at `Fixture.RetryInterval` and not in the Model |
| `StartActivityExecution` | response | `started=true` and a non-empty `run_id`, else refused; the start is the World's single declared start |
| `DescribeActivityExecution` (`include_outcome`) | response | `info.status` and `info.run_state` give `phase` (below); `info.attempt` is `attempt`. A non-OK Describe is refused |
| `PollActivityTaskQueue` | assign | `Matching.poll(attempt)`, with `attempt` from the response's `attempt`; an OK poll with an empty `task_token` is idle |
| `RespondActivityTaskCompleted` | answer | `Worker.respond_completed(attempt)`, `attempt` copied from the delivery |
| `RespondActivityTaskFailed` | answer | `Worker.respond_failed(retryable, attempt)`: `retryable` is `!failure.application_failure_info.non_retryable`, `attempt` copied from the delivery |
| `RequestCancelActivityExecution` | drive | `Caller.request_cancel` |

| `status` | `run_state` | `phase` |
| --- | --- | --- |
| `RUNNING` | `SCHEDULED` | `SCHEDULED` |
| `RUNNING` | `STARTED`, `CANCEL_REQUESTED` | `STARTED` |
| `COMPLETED` | any | `COMPLETED` |
| `FAILED` | any | `FAILED` |
| `CANCELED` | any | `CANCELED` |
| `TIMED_OUT` | any | `TIMED_OUT` |

Any other pair is unrepresentable. A Describe's event is a `Reach` with the projected `phase` and
`attempt` as `match_fields` and `Deadline.tick` as its hidden policy, so the judge may explain a
read by deadline ticks taken since the last call.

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
`Step` per plan entry, each followed by a Describe. Each case requires its counts, no finding, and
an observe-only replay of its calls (`driver.Observe`) that skips none.

| Case | Plan | Counts |
| --- | --- | --- |
| Complete | poll(1), respond_completed(1) | Accepted 1, Deliveries 1 |
| FailRetryable, FailNonRetryable | `maximum_attempts=1`: poll(1), respond_failed(retryable, 1), ending `FAILED/1` | Accepted 1, Deliveries 1 |
| RetryThenComplete | `maximum_attempts=2`: poll(1), respond_failed(true, 1), poll(2), respond_completed(2) | Accepted 2, Deliveries 2 |
| StaleCompletion | as RetryThenComplete, with respond_completed(1) after poll(2), answered `NOT_FOUND` | Accepted 2, Rejected 1, Deliveries 2 |
| CancelBeforeWorkerStart | request_cancel, ending `CANCELED/1` | Accepted 1 |
| CancelAfterCompletion | poll(1), respond_completed(1), request_cancel, answered `NOT_FOUND` | Accepted 1, Rejected 1, Deliveries 1 |
| IdlePoll | poll(1), respond_completed(1), then the namespace's long poll shortened to 3 s and poll(1), answered OK with an empty token | Accepted 1, Deliveries 1, Idle 1 |

Two setup failures are run errors, not findings: `TestUnreachableEndpoint` opens a session against
a closed port, and `ProvisionFailure` provisions a namespace that already exists.
