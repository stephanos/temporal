# Update conformance

This module binds the `Update` Model ([`../../python/update.py`](../../python/update.py)) to the
unmodified `service/history/workflow/update` package and `common/effect.Buffer`, and drives them
in process through the In-Process Harness that `umpire gen-go --harness` generates from the
Model. There is no server, cluster or wire. Nothing here is generated except `gen/`, which is
git-ignored and never committed.

| File | What it holds |
| --- | --- |
| `driver_test.go` | the driver: the fakes, the logger, the recording buffer, the caller guards and the Model's observation, in values that name no generated package |
| `subject_test.go` | the generated `Subject` for `update.py`, `TestGuard` and the Model's enums by name |
| `cover_test.go` | `RunCover` on the Model's empty World |
| `witness_test.go` | 21 `harness.Run` witnesses, one per scenario of `tests_update.py`, with the Go evidence of each |
| `control_test.go` | three `harness.Drive` controls that seed a defect into the shim |
| `findings_test.go` | the `Subject` for `update_intent.py`, a second adapter over the same driver, and four `ReproduceRecord` tests |

## Command

Run from the Temporal checkout, with the Umpire checkout beside it
([paired checkout](../../docs/paired-checkout.md)). Go always runs from this module with
`GOWORK=off`; the root `go.mod` does not name it. `mise -C` runs in the Umpire checkout, so every
path is absolute, and the tests run only after generation succeeds, never against a stale `gen/`.
Where builds go through a managed build launcher, run the whole command under it.

`make umpire-check-update-conformance`, from the Temporal checkout, runs this command with a fresh
records directory and requires a `pass` record for every test on its list. A test added here is
added to that list.

```sh
temporal=$(pwd -P) umpire=$(cd ../umpire && pwd -P)
mise -C "$umpire" exec -- cargo run -q --manifest-path "$umpire/Cargo.toml" -p umpire-cli -- \
  check explore native --record-out "$temporal/model/conformance/update/gen/records" \
  "$temporal/model/python/update_intent.py" &&
  mise -C "$umpire" exec -- cargo run -q --manifest-path "$umpire/Cargo.toml" -p umpire-cli -- \
  gen-go --harness "$temporal/model/python/update.py" \
  --out "$temporal/model/conformance/update/gen/update" --module temporal.local/umpire/update &&
  mise -C "$umpire" exec -- cargo run -q --manifest-path "$umpire/Cargo.toml" -p umpire-cli -- \
  gen-go --harness "$temporal/model/python/update_intent.py" \
  --out "$temporal/model/conformance/update/gen/updateintent" \
  --module temporal.local/umpire/updateintent --package updateintent &&
  cd "$temporal/model/conformance/update" &&
  GOWORK=off go test -json -tags test_dep -ldflags=-w -count=1 ./...
```

`--record-out` exits 2 with `File exists`, naming a record file such as
`no_waiter_left_behind.txtpb`, when the directory already holds records, so a second run of the
command needs another directory (the tests read `UMPIRE_UPDATE_RECORDS`, else `gen/records`).
The make target takes a fresh `mktemp -d` parent under `gen/` for each run. It also holds the lock
directory `.gen.lock` for the whole run, because every run writes the same generated modules,
so a second invocation waits for the first. After a killed run, remove the empty lock with
`rmdir`. The `--module` path must be dotted. `-ldflags=-w` skips DWARF,
which the sandboxed macOS build needs because it has no `dsymutil`.

## Identity

`ReviewedIRHash` pins the Model this mapping was reviewed against, and `ReviewedIntentIRHash` the
intent variant. `TestGuard` and `TestIntentGuard` fail when the generated Model's `IRHash` differs:
review the observation map and this table, then update the constant and bump `RealizeVersion`
(`temporal-update-subject/N`; `TestIdentity` requires a judged run to carry the hash).

## Observation map

The Subject observes the whole state, with no `ObservePartial`. Every field has one reading from
the unmodified package, through its exported API and the Subject's own fakes only. A Temporal test
logger is never used: it can fail a test on a soft assertion, which a witness expects.

| Field | Reading |
| --- | --- |
| `phase` | the `to-state` of the last `update state change` line the package logs at `Debug` through `WithLogger`, as the Model's name (`ProvisionallyAdmitted` is `PROVISIONALLY_ADMITTED`). `CREATED` while no line has been logged |
| `resident` | `Registry.Len() == 1`. Never `Find`, which can build a completed handle from the store |
| `client` | `WaitLifecycleStage(ctx, UNSPECIFIED, 0)` on the first `*Update` that `FindOrCreate` returned, which does not block (`update.go:163`). With no handle yet it is the Model's default `StageAdmitted` |
| `accepted_events` | the `UpdateAccepted` events that a commit made durable. The fake `EventStore` counts a write as pending, a commit makes it durable (as persistence does before `Apply`) and a rollback drops it |
| `effects` | the callback pairs registered and not yet applied or cancelled, in order: a recording wrapper of `effect.Buffer` |
| `can_add_event` | the store flag, set false by `close_workflow` |
| `cleared` | whether the driver called `Registry.Clear`, directly or through `force_terminate` |

Four readings are inferred rather than read from a field of the package. `phase` is the last logged
`to-state`, because the state is unexported: `ProvisionallyCompletedAfterAccepted`, which the
package assigns without logging (`update.go:681`, `:695`), is never visible between calls. `effects`
`prev` and `call` come from the logged change before a registration, and `sets` from the table
below. `accepted_events` and the events' ids come from the fake store. `cleared` is the driver's
own flag. The driver therefore rejects what would make these readings unsound, as harness errors:
a log line for another Update id or without a real change of state, a registration that does not
follow a state change made by the same call, and a registration that does not follow the store
write that its call makes (an acceptance writes `UpdateAccepted`, a response `UpdateCompleted`, a
rejection tells the store). It also checks what the package sends and writes: the outbound message
of `Registry.Send` (id `update-1/request`, instance id, sequencing event 4, the admitted request),
the acceptance's message id, sequencing id and request, the response's accepted event id and the
rejection's failure. Replies use the sequencing id that `Send` supplied.

How `client` reads:

- The stage ADMITTED or ACCEPTED maps to itself.
- COMPLETED with a success outcome maps to `SUCCESS`. A failure outcome is told apart by
  `proto.Equal`: the rejection's fixed failure is `REJECTION`, the response's own fixed failure
  `FAILURE` and `update.AcceptedUpdateCompletedWorkflowFailure` `ABORT_FAILURE`. The Subject sends
  the two worker failures distinct so that they read apart.
- An error maps by `errors.Is` against `AbortedByServerErr`, `AbortedByWorkflowClosingErr` and
  `consts.ErrWorkflowClosing`. `workflowTaskFailErr` is unexported, so it is the one
  `*serviceerror.WorkflowNotReady`, which only it produces (`TASK_FAILED`). Any other error, or
  status, is a harness error.

Each `effects` entry is derived from the state change the package logs just before it registers a
callback pair, plus what it did while registering:

| Pair | `call` | `prev` | `sets` |
| --- | --- | --- | --- |
| change to `ProvisionallyAdmitted` | ADMIT | the logged `from-state` | `StageAdmitted` |
| change to `ProvisionallyAccepted` | ACCEPT | the logged `from-state` | `StageAccepted` |
| change to `ProvisionallyCompleted` | REJECT or RESPOND, by the message being delivered | the logged `from-state` | `Completed(REJECTION)`, or `Completed(kind)` with `kind` from the fake store's `AddWorkflowExecutionUpdateCompletedEvent` |
| change to `ProvisionallyAborted` | ABORT | the logged `from-state` | by `prev`, below |

The ABORT row is the one piece of server logic the shim transcribes. A buffered abort always has
the reason WorkflowCompleted, and `reasonStateMatrix` (`abort_reason.go:52-64`) then gives
`WaitFailed(WORKFLOW_CLOSING)` for `Created`, `ProvisionallyAdmitted`, `Admitted` and `Sent`, and
`Completed(ABORT_FAILURE)` for every accepted or provisionally completed state. A wrong row shows
as an unexplained step at the call that registers the pair, or at the commit that settles it.

Facts: `Settled(call)` and `RolledBack(call)` list each callback that `Buffer.Apply` or `Cancel`
invoked, in invocation order, whatever the callback's own guard decided. `AdmitFailed(error)`
reports an `Admit` that returned `AbortedByWorkflowClosingErr`. Every step returns its facts
non-nil, so a callback that the Model does not expect is a finding.

## Caller guards

The Model disables some steps that the package would take, because no server caller makes them.
The Subject returns a disabled step before any Go call, so the harness checks that the Model
disables it too:

| Step | Disabled when | Because |
| --- | --- | --- |
| every action but `rollback` | the registry is cleared | the next `FindOrCreate` would write to a nil map |
| `admit` | not resident and not `CREATED` | a second Update of the id would be a new lifetime |
| `send` | `Registry.Send` returns no message | it only sends an Update in `Admitted` |
| `accept`, `reject`, `respond` | the registry is empty | there is no handle to deliver to |
| `abort` | a callback pair is pending, the registry is empty, or the reason is RegistryCleared | callers abort after `Cancel` or a fresh persist (`api.go:505-510`, `:739`), and only `Clear` aborts with RegistryCleared |
| `abort_accepted` | the store is open, the registry is empty, or the Update is not accepted | `RespondWorkflowTaskCompleted` calls it on a closed store (`api.go:487`), and the registry filters the states itself |
| `force_terminate` | the store is closed | `forceTerminateWorkflow` runs only on a running workflow (`context.go:1589`) |
| `close_workflow` | the store is already closed | one way |
| `commit`, `rollback` | no pair is pending | `Apply` and `Cancel` return false |

A message in the wrong state is not guarded: the package returns an `InvalidArgument` and fails a
soft assertion (`util.go:92`), and the Subject maps an `InvalidArgument` to `Rejected` only when
the logger saw that assertion during the call. Any other error is a harness error.

`force_terminate` composes the two exported calls: `Registry.Abort(WorkflowCompleted)`, then
`Clear`. `forceTerminateWorkflow` (`context.go:1583`) is unexported. The hand-written reading of
its effect on the registry is the Subject's own.

## Witnesses

`TestWitness` has one subtest for each of the 21 scenarios of `tests_update.py`, named as the
scenario is, and `TestWitnessesAreTheScenarios` fails when the two lists differ, or when a witness's actions are
not the scenario's, parsed from the decorated functions of `tests_update.py`. Each subtest also
requires the events and rejections the package wrote to the store, with their ids. Each subtest drives
the scenario's steps with `harness.Run` from the Model's start, so every step must be explained
with the full state observed, and then requires the exact log of what the package did: the Go
calls, the errors it returned and the callbacks it invoked. Seven of the scenarios add a pin:

| Scenario | Pin |
| --- | --- |
| `accept_and_respond_commit_in_registration_order` | the outbound envelope, and the acceptance's event id as `AcceptedEventID()` |
| `a_rolled_back_acceptance_from_admitted_restores_admitted`, `..._from_sent_restores_sent` | `AcceptedEventID()` is `common.EmptyEventID` after the rollback |
| `a_persistence_error_leaves_the_aborted_acceptance_detached_in_sent` | no registry holds the handle, and a waiter for acceptance is told ADMITTED (a `nil` error) when its soft timeout is zero, or gets its caller's expired deadline's error: no future was set. Both probes return at once, and a settled future would answer them |
| `clearing_a_sent_update_aborts_it_by_server` | the same zero-timeout waiter returns `AbortedByServerErr` |
| `a_valid_rejection_completes_the_update` | the stage is COMPLETED and the failure is the rejection's |
| `a_message_in_the_wrong_state_is_invalid` | three failed soft assertions, one per message |
| `a_completed_workflow_aborts_a_sent_update_with_an_error` | the aborted Update stays in the registry, and `FindOrCreate` returns the same handle as already existing |

`TestWaitersWakeAfterTheOutcome` runs in a `testing/synctest` bubble and parks a waiter for
acceptance on the accepted future before a commit that accepts and settles the Update in one
transaction, by a response and by an abort. It must read COMPLETED with the outcome, the order that
`update.go:681` and `:695` document. The race that the order prevents is not forced, so a regression
can pass a run, but a failing run is one.

## Cover

`TestCover` runs `harness.RunCover` on the empty World of the Model: 137 states, 636 transitions,
12 actions, 161 cases and 1126 steps, which are the Model's own counts (native and TLC agree). A
case that the Model does not explain fails its subtest and logs the entries. Do not edit the Model
or the shim to make it pass: a mismatch is a finding for a human.

## Controls

`TestControl` seeds one defect into the shim, never into the package, and requires the judge to
leave it unexplained at the named step of a witness that the healthy shim passes:

| Control | Defect | Witness | Unexplained at |
| --- | --- | --- | --- |
| `cleared-commit` | after `Clear`, `rollback` applies the buffer | `a_persistence_error_leaves_the_aborted_acceptance_detached_in_sent` | `History.rollback` |
| `reverse-apply` | `commit` replays the buffered effects in reverse | `accept_and_respond_commit_in_registration_order` | `History.commit` |
| `commit-cancels` | `commit` cancels the buffer | the same | `History.commit` |

## Findings

`update_intent.py` is a variant of `Update` that adds four claims of intended behaviour, each
refuted by the server as it is. `umpire check explore native --record-out` writes the shortest
refutation of each as a judged record, and `ReproduceRecord` drives the unmodified package along
it: the test passes if and only if the package refutes the same claim at the record's last step.

| Claim | Steps | Reading |
| --- | --- | --- |
| `no_delivered_waiter_left_behind` | 6: `admit, send, close_workflow, accept, clear, rollback` | **Defect, the production case.** A worker can send a close-workflow command with a trailing Acceptance for an Update it was sent. The handler processes messages that have no PROTOCOL_MESSAGE command after the commands (`workflow_task_completed_handler.go:203-211`, `:431`), and a closed store makes the Acceptance queue a provisional abort (`update.go:533`). A persistence error then clears the registry before `effects.Cancel` (`context.go:898-900` calling `Clear` at `:174`, then `respondworkflowtaskcompleted/api.go:702`). `Clear` skips the provisionally aborted Update (`abort_reason.go:48`) and drops the map, and the rollback restores Sent (`update.go:308-312`) without settling either future. The caller is told ADMITTED at its soft timeout, or gets its own deadline error. The fn-332.2 Codex review confirmed it in production |
| `no_waiter_left_behind` | 5: `admit, close_workflow, accept, clear, rollback` | **The same defect** for an Update that was never sent: the rollback restores Admitted. It is the checker's shortest path but omits the delivery that production has |
| `aborted_leaves_registry` | 2: `admit, abort(WORKFLOW_COMPLETED)` | **For the owner.** An aborted Update stays in the registry until `Clear`, because `registry.go:86-87` excludes only completed and rejected Updates, and a retry then finds it. It may be intended |
| `rejection_reported_distinctly` | 3: `admit, reject, commit` | **For the owner.** A rejection reads as COMPLETED with the rejection failure, as the API's lifecycle enum has no REJECTED stage. It is the API's contract, not a server defect |

A fifth observation has no record, because the Update API is outside the package:

- **For the owner: the link `Reason` of a failed Update.** `updateworkflow/api.go:286` tests only
  that the outcome is a failure and the stage COMPLETED, then sets the response's link `Reason:
  "Update rejected"` (`:294`). `statusCompleted` (`status.go:40`) and `statusRejected`
  (`status.go:31`) give the same shape, and `Find` builds a completed handle from the store
  (`registry.go:497`), so a worker's failure after a durable acceptance gets the reason of a
  rejection. It may be intended; it is not a claim here.

The witnesses pin the same behaviour, so a fix of the server changes a witness as well. The records
are regenerated by the command and never committed.

## Not covered

| Not covered | Reason |
| --- | --- |
| several Updates, a second registry lifetime, limits and `checkLimits` | out of the Model's scope |
| `AttachCallbacks`, `TryResurrect`, `RejectUnprocessed` | the Model has no action for them, and the fake store's `AddWorkflowExecutionOptionsUpdatedEvent` fails the run |
| blocking waits and their timeouts | the Model reads `client` without waiting; two pins above wait |
| a `rapid` or gomad inline-oracle check | optional in `PROOF.md`; a follow-up |
