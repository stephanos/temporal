# Recorded Workflow Event History

`two-activities.json` is one real Event History, judged offline against the unchanged `Activity`
Model by `tests/history.rs`. It proves that recorded bytes reach the Model through a log
realization and that the Model catches a seeded server defect. It says nothing about retries,
cancellation or timeouts.

## Provenance

Recorded, not hand-authored. [`capture/main.go`](capture/main.go) ran a Go SDK worker
(`go.temporal.io/sdk` v1.49.0) against `temporal server start-dev` (Temporal CLI 1.10.0, in-memory
persistence) on 2026-12-16 and wrote `GetWorkflowHistory` through `protojson`. The workflow runs two
activities with `RetryPolicy{MaximumAttempts: 2}` and a one-minute StartToClose timeout. A
(`Complete`, event 5) returns, and B (`FailForGood`, event 11) returns a non-retryable
application failure on attempt 1. The workflow catches B's error and completes.

Two values were rewritten after the capture, since they named the recording host:
the sticky task queue name prefix in two `WORKFLOW_TASK_SCHEDULED` events became `capture-host:`.
The worker identity is fixed in the capture program (`history-capture`).

To record again, from this directory (the module has its own `go.mod`; the gate never runs it):

```sh
temporal server start-dev --headless --port 17233
cd capture && GOWORK=off go run . --address 127.0.0.1:17233 --out ../two-activities.json
```

`GOWORK=off` is needed because a parent `go.work` (the workspace root's, or a lane's) does not
list this module, and Go then refuses to build it. The capture SDK, v1.49.0, is newer than the
`go.temporal.io/sdk` v1.48.0 the repository pins, because that was the version available offline
when recording; the events judged here are written by the server, not by the SDK.

Timestamps, run ids and request ids change with a recording, so a new recording needs the event
ids in `tests/history.rs` checked. The gate judges only the committed bytes. It was not recorded
from a `testcore` cluster: that needs the full server module graph, and the activity events this
fixture uses are written by the history service either way.

## Field map

`src/history.rs` writes one JSON object per activity event, in `eventId` order, and
`python/activity_history.py` reads it.

| History `eventType` | `event` | Model action | `state` it asserts |
| --- | --- | --- | --- |
| `ACTIVITY_TASK_SCHEDULED` | `scheduled` | start | `SCHEDULED`, attempt 1 |
| `ACTIVITY_TASK_STARTED` | `started` | `Matching.poll(attempt)` | `STARTED`, attempt |
| `ACTIVITY_TASK_COMPLETED` | `completed` | `Worker.respond_completed(attempt)` | `COMPLETED`, attempt |
| `ACTIVITY_TASK_FAILED` | `failed` | `Worker.respond_failed(retryable, attempt)` | `FAILED`, attempt |
| `WORKFLOW_EXECUTION_*`, `WORKFLOW_TASK_*` | none | dropped and counted | none |

- `activity` is the Scheduled event's id, as a string, and keys the run. The Started, Completed and
  Failed events name it in `scheduledEventId`.
- `attempt` is the Started event's `attempt`; a close event reads it from the Started event its
  `startedEventId` names.
- `retryable` is false when `failure.applicationFailureInfo.nonRetryable` is true or its `type`
  is in the Scheduled event's `retryPolicy.nonRetryableErrorTypes`. It is not read from
  `retryState`, which would restate the verdict the Model judges.
- The World is per group of activities: `maximum_attempts` is the Scheduled event's
  `retryPolicy.maximumAttempts`, and every timeout is `none`. The `state` of each event has
  `cancel_requested` false and every countdown `null`.
- The `state` is what the event type claims (the activity is now `COMPLETED`), a function of the
  event type and attempt. The Model judges whether that step was possible, not whether the server
  told the truth about the state.

## Limits

The flattener refuses, naming the `eventId`: malformed JSON, an `eventId` that does not increase,
an undeclared `eventType`, a `scheduledEventId` or `startedEventId` that names no earlier event
of its kind, `maximumAttempts` of 0 or above 3 (the Model's `MAX_ATTEMPTS`), a Started `attempt`
above 1, and `ACTIVITY_TASK_TIMED_OUT`, `ACTIVITY_TASK_CANCEL_REQUESTED` and
`ACTIVITY_TASK_CANCELED`. It reads the protojson dialect (`EVENT_TYPE_*`, int64 as strings or
numbers), not the short names older tools wrote.

Also refused: a Scheduled event with a nonzero `scheduleToCloseTimeout`, since a global deadline
can end a retryable failure, a Failed event whose `failure` has no `applicationFailureInfo`
(a server or other failure kind), and a close event whose `startedEventId` belongs to another
activity than its `scheduledEventId`. `startToCloseTimeout` and `heartbeatTimeout` are not judged:
the fixture's 60s StartToClose is accepted and ignored, as the Model's World binds every timeout
`none`.

Not covered: retries, cancellation, timeouts and ticks, Workflow Tasks, Updates, Nexus and Timers,
continued-as-new chains, binary History input. These are later fn-333 work. The Model was written
from standalone activities; a workflow activity differs in that its Started event is written at
close with the final attempt.

## Seeds

| Test | Edit of the fixture | Reported |
| --- | --- | --- |
| `healthy_history_is_accepted` | none | exit 0, `runs=2 findings=0`, each run `accepted=2 events=2` |
| `a_retryable_failure_that_closes_is_unexplained` | B's `nonRetryable` true to false | `unexplained` at `ActivityHistory.failed` on event 13: a retryable failure at attempt 1 of 2 retries, so a close skipped the retry |
| `a_close_after_a_close_is_unexplained` | B's Failed becomes a second Completed of A | `unexplained` at `ActivityHistory.completed` on event 13: A is already closed |

Each seed edits the parsed JSON of the fixture and fails the test if the member or event it edits
is missing. Further tests cover a failure type listed in `nonRetryableErrorTypes` (accepted), two
Worlds in one History, and the flattener's refusals.
