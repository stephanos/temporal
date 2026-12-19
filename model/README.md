# Temporal Python Models

One Umpire Python project for the Temporal consumer, so its Models share `stdlib/`, the one shared-library directory (renamed from `lib/` to match fn-332 R1):

- `activity.py`: the feature activity Model, ported from `archive/wasm-live/model/feature/activity/model.rs`.
- `protocol.py`: the standalone activity protocol Model, ported from
  `archive/wasm-live/model/shared/protocol/activity/model.rs`. It is authored from the pinned API, not from the
  feature Model.
- `stdlib/countdown.py`, `stdlib/closable.py`: countdown mechanics and closure laws, with no actors,
  World or Model.
- `stdlib/deadlines.py`: Temporal's `TimeoutType`, the `Expired` fact and `expiring`, the one place
  that orders the deadlines (see [Expiry facts](#expiry-facts)).
- `update.py`: one Workflow Update in one Update Registry lifetime, authored from
  `service/history/workflow/update` (see [The Update Model](#the-update-model)).
- `update_intent.py`: a variant of `Update` with four intended behaviours the server does not
  have. Its `known(...)` entries scope the expected refutations, which `conformance/update`
  replays against the package (see [Findings](conformance/update/README.md#findings)).
- `activity_history.py`: a log realization that judges a recorded Workflow Event History against
  `Activity` (`umpire judge --log`); see `python-checks/testdata/history/README.md`.
- `tests_activity.py`, `tests_protocol.py`: scenarios and a search on each Model's default World,
  and groups that need their own World. `tests_update.py`: the Update's named server paths.

From the workspace root, with the sibling framework checkout:

```sh
model_dir="$PWD/temporal/model"
mise -C umpire exec -- cargo run -p umpire-cli -- check explore native "$model_dir"
UMPIRE_BACKENDS=require mise -C umpire exec -- cargo run -p umpire-cli -- check explore tlc \
  "$model_dir/activity.py" "$model_dir/protocol.py" "$model_dir/update.py"
mise -C umpire exec -- cargo run -p umpire-cli -- test "$model_dir"
```

Native exploration checks that every counterexample of each Update intent claim matches its
`known(...)` pattern. The TLC command above selects the three healthy Models while support
for checking the scoped expectations in `update_intent.py` is pending.

`--world FIELD=VALUE` overrides a Model's default World in `pyproject.toml` (Activity: three
attempts; Protocol: two; both with one-tick ScheduleToStart and StartToClose and no global or
heartbeat deadline), for example
`--world schedule_to_close=3`. `none` is an absent deadline. The Update Model has no World.

## Correspondence with the Rust Model

Actions take the server's RPC-aligned names. Delivery is the server's own step, so `poll` is a
`Matching` System action; worker replies and heartbeats are Client actions of `Worker`.

| Rust | Python |
| --- | --- |
| `Client::Cancel` | `Caller.request_cancel` (`RequestCancelActivityExecution`) |
| `Worker::Poll(u8)` | `Matching.poll(attempt)` (`PollActivityTaskQueue`); the domain reads `World.maximum_attempts` |
| `Worker::RespondCompleted` | `Worker.respond_completed(attempt)` |
| `Worker::RespondFailed { retryable }` | `Worker.respond_failed(retryable, attempt)` |
| `Worker::Heartbeat` | `Worker.record_heartbeat(attempt)` (`RecordActivityTaskHeartbeat`) |
| `Worker::RespondCanceled(u8)` | `Worker.respond_canceled(attempt)` |
| `#[internal] Deadline::Tick` | `Deadline.tick`, a System action |
| `fair_worker(world)` assumption | `fair_worker: Scope = fair(poll, respond_completed)`; each `poll` value is fair on its own |

Every invariant and postcondition keeps its Rust name. Postconditions that the Rust Model judges
on every action are step invariants here (`terminal_remains`, `closed_rejects`,
`global_never_replenished`, `attempt_changes_only_on_retry`); the per-action ones are trailing
asserts of their action (`started_cancel_is_pending` on `request_cancel`,
`heartbeat_preserves_attempt_and_global` on `record_heartbeat`, `tick_descends_and_expires`,
`countdowns_decrement` and `tick_priority` on `tick`). `eventually_closed` keeps its name.

The five one-step Rust progress claims about `RespondFailed` (`pending_retryable_failure_fails`,
`pending_nonretryable_failure_fails`, `ordinary_retry_rearms`, `ordinary_retry_at_cap_fails`,
`ordinary_nonretryable_failure_fails`) keep their names as trailing asserts of
`respond_failed`: an accepted failure from the trigger state reaches the target. See the next
section for why they are not progress claims.

Rust disables a step by falling through; Python disables only by a leading precondition. So
`poll` and `respond_canceled` state the union of their accepting and rejecting cases as the
precondition (`self.phase == Phase.SCHEDULED or self.stale(attempt)`), and the Worker actions
carry `# noqa: UMP313` because their preconditions are intended.

## Late worker answers (owner decision, 2026-12-10)

A task token names one attempt, so `respond_completed`, `respond_failed` and
`record_heartbeat` take an `attempt` input, as `respond_canceled` does: an answer or heartbeat
from another attempt of an open activity is rejected with `NOT_FOUND` and changes nothing. The
Rust Model has no such input, so this is a deliberate difference from its graph. Reached states
are unchanged. Every added edge is a `NOT_FOUND` self-loop of `respond_completed(attempt=k)`,
`respond_failed(retryable=r, attempt=k)` or `record_heartbeat(attempt=k)` from an open
(Scheduled or Started) state whose attempt is not `k`: four catalog entries times
`maximum_attempts - 1` stale values per open state. Accepting edges are the Rust ones, now
labelled with the current attempt. In `tests_activity.py`,
`a_late_answer_from_an_earlier_attempt_is_not_found` shows a late attempt-1 completion and
failure rejected while attempt 2 runs, and `a_late_heartbeat_from_an_earlier_attempt_is_not_found`
a late attempt-1 heartbeat (and one naming a future attempt) rejected while attempt 2 heartbeats.

The five `RespondFailed` progress claims cannot stay progress claims under this decision. An
exact selector must give `attempt` a closed value, so `only(respond_failed(retryable=True))`
is refused (`UMP509`). Listing every attempt admits the stale self-loops, and each claim is
refuted with a cycle. Adding `fair(...)` holds only without `within=1`, and on a World with
fewer than three attempts the selector names entries the catalog lacks (a run error). No
selector can say "the current attempt", so the claims are trailing asserts of `respond_failed`
instead. They keep the one-step result of an accepted current-attempt failure, but not the
progress claims' other half: that the failure is enabled in every trigger state. A precondition
that disabled it there would still satisfy the five asserts.

`running_failure_is_accepted` restores that half by name, without exact inputs: under
`answered: Scope = only(respond_failed) | fair(respond_failed)`, every Started activity leaves
Started. Each attempt's failure is fair on its own, so a path that only takes stale answers is
unfair. A mutant whose `respond_failed` precondition excludes a pending cancellation refutes it
(a cycle; a deadlock with one attempt) while the five asserts still hold. The protocol Model
has the same claim over `Lifecycle.EXECUTING`.

Not modelled, left for the realization (fn-326): an answer or heartbeat naming a future attempt
of an open activity is rejected `NOT_FOUND` here like a past one, and an answer or heartbeat to a
closed activity is disabled (no edge) rather than rejected. The server's actual responses to both decide whether
the Models need another rejection.

## Expiry facts

As in Rust, a Tick that expires a budget emits exactly one fact naming the expiry that decides,
`Expired(timeout=...)` (the Rust feature's `ExpiredDeadline`, the protocol's `Expired`); a Tick
that expires nothing emits none. Both Models import the fact and its `TimeoutType` from
`stdlib/deadlines.py`, so the refinement's facts correspond by construction. `expiring` orders the
expired budgets, ScheduleToClose, StartToClose, Heartbeat, then ScheduleToStart, and is the only
place that order is written: each `tick` calls it on the consumed budgets, and each Model's
property `due` calls it on the budgets one tick ahead, which the priority claims read
(`tick_priority` here, `local_expiry_priority_retains_its_cause` in the protocol). A defect at
`tick`'s call site therefore disagrees with the claims.

The fact is what tells a StartToClose expiry from a Heartbeat one in this Model, whose state
does not record the cause. In `tests_activity.py` and `tests_protocol.py`, the default group
asserts the StartToClose fact with `emits`, and the `deadlines` group (its World is in each
file's docstring: StartToClose 3, Heartbeat 2) shows a missed heartbeat expiring first, a
heartbeating attempt expiring StartToClose, and a simultaneous expiry decided by priority.
Both Models read the order from `expiring`, so their claims cannot tell a wrong order from a right
one; the `deadlines` group is what guards it. `python-checks/tests/scenarios.rs` runs every
group on its World through `umpire test` in-process (the table is `GROUPS` in
`tests/common/mod.rs`), and `mutants.rs` pins that an `expiring` with StartToClose and Heartbeat
swapped fails exactly the two simultaneous-expiry scenarios. The test files import `Expired` and
`TimeoutType` through their Model's module, since a test file may import from that module only
(`UMP803`).

The four budgets stay separate fields with plain helper calls. A `DeadlineSet` bundling them
with their tick, clear and laws waits for fn-328 Components: a library function may not assign
through a parameter (`UMP705`), and one Record field would change the state shape that the
refinement's `@abstraction`, the agreement goldens and the realization depend on.

## Activity counts

One-off evidence, not pinned: the agreement check below pins four of these Worlds. On
2026-12-10, `umpire check explore native` and `check explore tlc` (`UMPIRE_BACKENDS=require`)
agreed on every World below: same outcome, all 21 claims hold, and TLC's distinct states
equal the reached states. "Rust" is the Model before the late-answer decision, whose graph
equals the Rust Model's; "now" adds the stale answers and heartbeats. After the late-heartbeat
input (also 2026-12-10), `check explore native` recounted every World: states and depths are
unchanged, and TLC's agreement was rerun only on the Worlds the agreement check pins. Timeouts are
ScheduleToStart, StartToClose, ScheduleToClose, Heartbeat (`-` absent).

| World | max | timeouts | states | edges (Rust) | edges (now) | depth |
| --- | --- | --- | --- | --- | --- | --- |
| default | 3 | 1,1,-,- | 21 | 96 | 168 | 6 |
| absent | 3 | -,-,-,- | 18 | 84 | 156 | 6 |
| s2s3 | 3 | 3,-,-,- | 27 | 132 | 252 | 7 |
| stc3 | 3 | -,3,-,- | 33 | 219 | 387 | 8 |
| s2c3 | 3 | -,-,3,- | 39 | 264 | 480 | 8 |
| hb3 | 3 | -,-,-,3 | 33 | 219 | 387 | 8 |
| stc1_s2c1_hb1 | 3 | -,1,1,1 | 21 | 96 | 168 | 6 |
| stc1_hb1 | 3 | -,1,-,1 | 21 | 93 | 165 | 6 |
| all1_max1 | 1 | 1,1,1,1 | 7 | 20 | 20 | 2 |
| all2 | 3 | 2,2,2,2 | 44 | 320 | 576 | 8 |
| all3 | 3 | 3,3,3,3 | 87 | 747 | 1347 | 9 |

The five state invariants are inductive on every World.

## The protocol Model

`protocol.py` keeps the Rust protocol's full state and names: `lifecycle`, `attempt`,
`cancellation_pending`, `terminal_outcome`, `retained_failure` and the four latent budgets
`queued_budget`, `attempt_budget`, `execution_budget` and `heartbeat_budget`. Its actors,
Client actions, inputs and rejections are the feature Model's, so a refinement can pair them.

| Rust | Python |
| --- | --- |
| `Client::RequestCancel` | `Caller.request_cancel` |
| `Worker::Deliver(u8)` | `Matching.poll(attempt)`, a System action |
| `Worker::Complete` | `Worker.respond_completed(attempt)` |
| `Worker::Fail { retryable }` | `Worker.respond_failed(retryable, attempt)` |
| `Worker::Heartbeat` | `Worker.record_heartbeat(attempt)` |
| `Worker::AcknowledgeCancel(u8)` | `Worker.respond_canceled(attempt)` |
| `#[internal] Timer::Tick` | `Deadline.tick`, a System action |
| `#[effect] finish` | `close(result)`, which also sets the terminal outcome |
| `#[effect] consume`, `schedule_retry` | `consume`, `retry` |

Every invariant and postcondition keeps its Rust name. The four invariants are inductive. The
postconditions that judge every action are step invariants (`terminal_is_final`,
`rejection_preserves_full_state`, `attempt_changes_only_by_retry`,
`retry_rearms_queue_preserves_execution`, `spanning_budget_never_increases`,
`pending_failure_is_not_acknowledgement`). The per-action ones are trailing asserts:
`cancellation_request_preserves_running_timers` on `request_cancel`,
`heartbeat_resets_only_its_interval` on `record_heartbeat`, and `every_live_budget_descends`,
`execution_expiry_dominates`, `local_expiry_priority_retains_its_cause` and
`pending_expiry_is_not_acknowledgement` on `tick`. The Rust nested `if` of
`local_expiry_priority_retains_its_cause` becomes the property `due`, the expiry the next Tick
selects by `stdlib/deadlines.py`'s priority, and `due_cause`, the failure that expiry retains
through the module function `cause`. The claim reads `due_cause` because the subset narrows an
optional only in a local or a field, not in `before(self).due`.

The World admits each present timeout from one to three ticks (`between(1, MAX_TICKS)`), so
a present-zero budget is refused by the World bounds, and an absent timeout (`none`) stays
distinct from any present value.

`tick` emits the `Expired` fact of [Expiry facts](#expiry-facts) and keeps the cause in
`retained_failure` too, as the Rust Model does.

Deferred:

- **`view.rs`.** The public projection is not Model logic. The refinement relation is
  full-state, so no view is ported; an `ObservableModel` view can follow once fn-287.5 lands.
- **`RawStart::into_effective`.** The raw-request defaults (the standalone waiting default,
  refusing an absent StartToClose together with an absent ScheduleToClose) belong to the
  realization (fn-326). The World here is the effective parameters.

`tests_protocol.py` runs the README's three minimal discriminators (a pending retryable
failure closes Failed without retry; pending StartToClose and Heartbeat expiries close
TimedOut with their cause), the acknowledgement trace, and a late attempt-1 answer rejected
while attempt 2 runs. The Heartbeat traces need their own World and run in the `heartbeat`
group (the command is in the file's docstring): the pending Heartbeat expiry, and a heartbeat
from the attempt that timed out on its heartbeat, rejected while attempt 2 heartbeats.

## Refinement

`protocol.py` declares `refines=Activity`, the relation's direction in Rust
(`archive/wasm-live/model/feature/activity/refinement_checks.rs`: the protocol refines the feature). Its
`@abstraction` ports `projection::feature_state`: `phase` from the lifecycle and terminal
outcome, every budget under the feature's name, and no image of `retained_failure`. The Rust map
is partial; this one is total, its last arm `TIMED_OUT`, and the check would report any state
that needed it. There is no action map: Client actions correspond by `Actor.method`, and a System
step (`Matching.poll`, `Deadline.tick`) either matches an `Activity` System step or stutters.

`umpire check explore native protocol.py` reports the relation on the default World;
`python-checks/tests/refinement.rs` pins it on the twelve selected Worlds of
`archive/wasm-live/model/shared/protocol/activity/tests.rs` at the Rust bound of 4096 states. Every one holds. The
edges are the protocol's edges with the stale answers and heartbeats, and the stutters are
exactly the rejected stale `Matching.poll` edges, which change nothing in either Model. A stale
answer or heartbeat is a Client rejection that `Activity` makes too, so it is no stutter.

| World | refinement Activity |
| --- | --- |
| 1/1,1,none,none | holds (22 edges, 0 stutters) |
| 3/1,1,none,none | holds (282 edges, 30 stutters) |
| 3/none,none,none,none | holds (159 edges, 18 stutters) |
| 2/1,1,none,none | holds (116 edges, 9 stutters) |
| 1/none,none,3,none | holds (53 edges, 0 stutters) |
| 3/none,none,none,2 | holds (459 edges, 50 stutters) |
| 3/3,3,3,3 | holds (1350 edges, 150 stutters) |
| 2/1,1,1,1 | holds (78 edges, 6 stutters) |
| 2/none,2,none,2 | holds (261 edges, 21 stutters) |
| 3/3,1,3,none | holds (818 edges, 94 stutters) |
| 2/none,3,3,2 | holds (552 edges, 45 stutters) |
| 3/2,none,none,none | holds (210 edges, 24 stutters) |

The Rust controls that edit the protocol state map or its graph are each one exact edit of
`protocol.py`, pinned `refuted` with the action and kind of the reported failure:

| Control | World | refuted at | kind |
| --- | --- | --- | --- |
| erased heartbeat budget (`@abstraction`) | 3/3,3,3,3 | `Matching.poll` | `no-abstract-step` |
| defaulted spanning budget (`@abstraction`) | 3/3,3,3,3 | `Caller.request_cancel` | `no-abstract-step` |
| countdown skips heartbeat | 3/3,3,3,3 | `Deadline.tick` | `no-abstract-step` |
| heartbeat does not reset | 3/3,3,3,3 | `Worker.record_heartbeat` | `no-abstract-step` |
| retry replenishes spanning budget | 3/3,1,3,none | `Worker.respond_failed` | `no-abstract-step` |
| local expiry outranks spanning expiry | 3/3,3,3,3 | `Deadline.tick` | `no-abstract-step` |
| retry outranks spanning expiry with its fact kept | 3/3,3,3,3 | `Deadline.tick` | `no-abstract-step` |
| swapped expiry fact | 3/none,none,none,2 | `Deadline.tick` | `no-abstract-step` |
| cancellation acknowledgement completes | 3/3,3,3,3 | `Worker.respond_canceled` | `no-abstract-step` |
| rejection becomes acceptance | 3/3,3,3,3 | `Worker.respond_completed` | `outcome-differs` |
| start at attempt two | 3/3,3,3,3 | start | `start-not-allowed` |

A budget of four states cuts the exploration and the relation holds incomplete. Rust reports
"local expiry outranks spanning expiry" by its fact; here the check meets its state first (the
attempt retries with a StartToClose fact where `Activity` times out). "Swapped expiry fact"
reports a Heartbeat expiry as StartToClose: it reaches `Activity`'s state and differs in its
fact alone. Rust reports that as "emits different facts"; here `facts-differ` belongs to a
Client step (fn-332.1's acceptance was amended to match): a `Deadline.tick` edge that no
`Activity` System step matches, facts included, is `no-abstract-step`, whose message shows the
same state change with the two facts (pinned). The relation
checks rejection sets statically (`UMP825`), so "rejection becomes acceptance" narrows the stale
answer's guard rather than dropping its `raise`: a stale completion is accepted and changes
nothing. The erased budget passes `countdown.arm(None)`, because a bare `None` is refused as a
constructor argument of `Activity(...)` (`UMP608`).

Rust controls with no form here, because the Python relation has no action or outcome map to
edit:

- **Tick stutter, Heartbeat stutter** (`refinement_checks.rs:115-124`): they map an action to a
  stutter. Correspondence is by name, and only a System step can stutter.
- **Wrong action projection** (`:130-136`): it maps `Fail { retryable }` to the other
  `retryable`. Inputs correspond by name and value.
- **Erased rejection outcome** (`:137-138`): it maps every outcome to accepted. Outcomes are
  compared as they are.

### Seeded mutants

`python-checks/tests/mutants.rs` ports the twenty protocol source-only mutants of
`archive/wasm-live/model/shared/protocol/activity/mutants.rs`, each one exact edit of `protocol.py` in a named method
that touches no claim line: no `assert` statement, no `@property` or module function a claim
reads, and nothing from the first `@invariant` on (`claim_lines`, itself tested against edits of
each kind). On the Rust harness's World
(`3/3,2,3,2`) each mutant's reached graph, facts included, differs from the healthy one, and the
claims it refutes are pinned. The two priority mutants skip a budget at `tick`'s call to
`expiring` (a never-expired `1` in its place), as the Rust ones skip a branch.

| Mutant | refuted claims |
| --- | --- |
| `frozen-<budget>` (four) | `every_live_budget_descends` |
| `uncleared-<budget>` (four) | `exact_budget_arming` |
| `erased-queued-budget` | `exact_budget_arming`, `retry_rearms_queue_preserves_execution` |
| `erased-execution-budget` | `heartbeat_resets_only_its_interval`, `exact_budget_arming` |
| `erased-attempt-budget` | `exact_budget_arming` |
| `erased-heartbeat-budget` | `exact_budget_arming` |
| `wrong-retry-waiting-reset` | `retry_rearms_queue_preserves_execution` |
| `replenished-spanning-budget` | `every_live_budget_descends`, `spanning_budget_never_increases` |
| `wrong-heartbeat-reset` | `heartbeat_resets_only_its_interval` |
| `wrong-global-priority` | `execution_expiry_dominates`, `positive_bounded_budgets` |
| `wrong-local-priority` | `local_expiry_priority_retains_its_cause`, `positive_bounded_budgets` |
| `wrong-expiry-fact` | none: three scenarios catch it |
| `wrong-pending-timeout-outcome` | `pending_expiry_is_not_acknowledgement`, `pending_failure_is_not_acknowledgement` |
| `wrong-pending-failure-outcome` | `pending_failure_is_not_acknowledgement` |

`wrong-expiry-fact` reports a StartToClose expiry as Heartbeat. No claim reads a fact, so it
refutes no law. Over every scenario group, exactly the protocol's three StartToClose expiries
fail on it: `a_pending_start_to_close_expiry_times_out` (default World) and the `deadlines`
group's heartbeating and simultaneous expiries. The harness runs `umpire test` in-process on a
copy of the project to pin that.

An edit whose text no longer occurs exactly once fails its test, in both files, so a later edit
of `protocol.py` cannot leave a control equal to the healthy source.

## Protocol counts

One-off evidence, not pinned: the agreement check pins four of these Worlds. Native and TLC
agreed as for the Activity Model; all 17 claims hold on every World. "Rust" is
the Model without the late-answer input, whose counts equal the Rust fixtures in
`archive/wasm-live/model/shared/protocol/activity/expected/worlds.txt.snap`. Each added edge is again a `NOT_FOUND`
self-loop of a stale `respond_completed`, `respond_failed` or `record_heartbeat`. The edges (now)
were recounted natively after the late-heartbeat input, as for the Activity Model.

| World | max | timeouts | states | edges (Rust) | edges (now) | depth |
| --- | --- | --- | --- | --- | --- | --- |
| 00 | 1 | 1,1,-,- | 9 | 22 | 22 | 2 |
| 01 | 3 | 1,1,-,- | 37 | 162 | 282 | 6 |
| 02 | 3 | -,-,-,- | 21 | 87 | 159 | 6 |
| 03 (default) | 2 | 1,1,-,- | 23 | 80 | 116 | 4 |
| 04 | 1 | -,-,3,- | 14 | 53 | 53 | 4 |
| 05 | 3 | -,-,-,2 | 44 | 259 | 459 | 8 |
| 06 | 3 | 3,3,3,3 | 90 | 750 | 1350 | 9 |
| 07 | 2 | 1,1,1,1 | 16 | 54 | 78 | 4 |
| 08 | 2 | -,2,-,2 | 33 | 177 | 261 | 7 |
| 09 | 3 | 3,1,3,- | 69 | 442 | 818 | 7 |
| 10 | 2 | -,3,3,2 | 59 | 372 | 552 | 8 |
| 11 | 3 | 2,-,-,- | 27 | 114 | 210 | 6 |

## Agreement check

`python-checks` is a small Cargo crate with its own workspace that depends only on the
sibling framework's current crates. It holds the refinement, mutant and scenario checks above
and this agreement check. For each Model and World below it lowers the Model with
the project's `stdlib/`, passes `validate()`, and pins the interpreter's reached states, edges and
every claim's verdict (all hold). It also pins the edges without the stale `NOT_FOUND` answers
against the Rust Model's count. Worlds are bound by field name. Under `UMPIRE_BACKENDS=require` TLC checks the emitted module
too and must give the same class, the same reached states and the same verdict per claim; each
such case writes TLC's output and the comparison to `.umpire/evidence/agreement/`.

```sh
make -C temporal model-python-check      # interpreter only, about 3 s
make -C temporal model-python-validate   # with required TLC, about 1 min
```

| Model | World | states | edges | edges without stale answers (= Rust) |
| --- | --- | --- | --- | --- |
| Activity | 3/1,1,none,none (default) | 21 | 168 | 96 |
| Activity | 3/3,3,3,3 | 87 | 1347 | 747 |
| Activity | 3/3,1,3,none | 45 | 570 | 306 |
| Activity | 3/none,none,none,2 | 27 | 276 | 156 |
| Protocol | 2/1,1,none,none (default) | 23 | 116 | 80 |
| Protocol | 3/3,3,3,3 | 90 | 1350 | 750 |
| Protocol | 2/none,3,3,2 | 59 | 552 | 372 |
| Protocol | 3/3,1,3,none | 69 | 818 | 442 |
| Update | none | 137 | 636 | 636 (no stale answers) |

A World is `maximum_attempts/schedule_to_start,start_to_close,schedule_to_close,heartbeat_timeout`.
States are the same with and without the stale answers.

## The Update Model

`update.py` models one Workflow Update in one Update Registry lifetime, authored from
`service/history/workflow/update` at Temporal `836249e751` (fn-332.2). The fn-304.2 port served
as a checklist only. The Update starts absent. `admit` creates it, and `clear` or
`force_terminate` ends the lifetime, after which only `rollback` is enabled. The Model has 468
lines after `umpire fmt`, above the 250-line target. About 140 of them are the enums, Records and
constants that name the server's states, reasons and results, and about 40 are `reported`, the
row-by-row transcription of `reasonStateMatrix` that the abort claims read.

### Observation map

Every field has one reading from the unmodified package and its callers, and no server states
are merged.

| Field | Reading |
| --- | --- |
| `phase` | The server `state`: the `to-state` of the last `update state change` line that the package logs at `Debug` through `WithLogger` (`util.go:111`). |
| `resident` | `Registry.Len() == 1`. Not `Find`, which can build a completed handle from the store. |
| `client` | `WaitLifecycleStage(ctx, UNSPECIFIED, 0)` on the original `*Update`. It returns a stage (ADMITTED, ACCEPTED), an outcome kind (worker success or failure, a rejection, or `AcceptedUpdateCompletedWorkflowFailure`) or an error kind (`AbortedByServerErr`, `AbortedByWorkflowClosingErr`, `consts.ErrWorkflowClosing`, `workflowTaskFailErr`). |
| `accepted_events` | The number of `UpdateAccepted` events in the fake store's committed history. An event is durable only after `Apply`, and each acceptance in a committed buffer counts once. Events survive completion and abort. |
| `effects` | The pending callback pairs in registration order, recorded by an `EventStore` wrapper that delegates to `effect.Buffer`. Each entry has the call that registered it, the logged `from-state` its rollback restores, and what its commit reports to `client`. An admission reports ADMITTED and an acceptance ACCEPTED. A rejection or a response reports its outcome kind; the response's kind is taken from the fake store's `AddWorkflowExecutionUpdateCompletedEvent` hook. An abort reports the `reasonStateMatrix` entry for its reason and logged `from-state`. |
| `can_add_event` | The fake store's `CanAddEvent()`. |
| `cleared` | Whether the driver has called `Registry.Clear`, directly or through `forceTerminateWorkflow`. |

`ProvisionallyCompletedAfterAccepted` never shows between calls: `:682` and `:696` assign it
without `setState`, and the next callback of the same replay leaves it. It appears in the log
only as a `from-state`. The invariant `commit_local_state_stays_inside_a_commit` checks this.
`ProvisionallyAdmitted` shows only after a buffered admission (`admit(immediate=False)`).

Facts:

- `Settled(call)` and `RolledBack(call)`: each callback that `commit` (`Apply`) or `rollback`
  (`Cancel`) invokes, in invocation order. The wrapper records the invocation whatever the
  callback's own guard decides.
- `AdmitFailed(error)`: a closed-store `Admit` returns `AbortedByWorkflowClosingErr` and still
  aborts the Update. A call that returns an error and changes nothing (`checkStateSet`, `:832`) is
  a rejection with `INVALID_ARGUMENT`.

### Package calls and caller sequences

The actions are calls of the package. Some guards come from the callers, which fix when a call is
made; the table cites them. The Model admits some sequences that the package's Go tests make but
no server caller does. The scenarios mark these as "package".

| Action | Go | What the callers add |
| --- | --- | --- |
| `Caller.admit(immediate)` | `FindOrCreate` + `Admit` | The Update API admits over `effect.Immediate` (`updateworkflow/api.go:167`), and only on a running workflow (`:121`). A buffered admission and a closed-store admission are package paths (`update_test.go:140-175`). |
| `History.send` | `Registry.Send`, Admitted to Sent | |
| `Worker.accept`, `reject`, `respond(success)` | `OnProtocolMessage`; a closed store aborts every message but a rejection (`:536`) | An `INVALID_ARGUMENT` makes the handler fail the task (`workflow_task_completed_handler.go:431`), so the caller rolls back and then aborts with WorkflowTaskFailed (`api.go:505-510`). The Model also allows a commit after a rejected message; that sequence is package-only. |
| `History.abort(reason)` | `Registry.Abort` over `effect.Immediate`, for WorkflowCompleted, WorkflowContinuing and WorkflowTaskFailed | No buffered effects: callers run it after `Cancel` (`api.go:506-510`), after a fresh persist (`:739`), or outside the workflow-task transaction. |
| `History.abort_accepted` | `AbortAccepted(WorkflowCompleted, effects)` | Only on a closed store (`api.go:487`; `CanAddEvent` is `IsWorkflowExecutionRunning`, `workflow/util.go:243`). |
| `History.clear` | `ContextImpl.Clear` (`context.go:174`, from the persistence-error defer at `:900`), so `Registry.Clear` with RegistryCleared | |
| `History.force_terminate` | `forceTerminateWorkflow` (`context.go:1583`): `Registry.Abort(WorkflowCompleted)` at once, then `Clear` | It runs inside `UpdateWorkflowExecutionAsActive` on a history or mutable-state size limit, with the task's buffer still pending, and only while the workflow runs (`:1589`). The handler then rolls back (`api.go:703`). |
| `History.commit`, `rollback` | `Buffer.Apply` (`api.go:747`), `Buffer.Cancel` (`api.go:703`) | |
| `History.close_workflow` | `CanAddEvent` becomes false, one way | |

The claims, each citing its Go line in the source:

- `settled_is_final`: Completed and Aborted stay.
- `acceptance_is_written_once`: at most one durable acceptance event, never removed. Each
  committed acceptance counts, so two writes in one transaction would refute it.
- `an_abort_reports_its_reason_state_matrix_entry`,
  `a_terminated_update_reports_its_reason_state_matrix_entry` and
  `a_cleared_update_reports_aborted_by_server_unless_accepted`: after an immediate abort, `client`
  equals `reported(reason, phase before, client before)`. That function is `reasonStateMatrix`
  transcribed row by row, independently of the Model's `abort_result`, with `WaitLifecycleStage`'s
  fall-through on `registryClearedErr` (`:189`, `:230`).
- `a_task_failure_spares_an_accepted_update` and
  `clear_skips_a_settled_or_provisionally_aborted_update`: the matrix's empty rows change nothing.
- `acceptance_outlives_early_errors`: once acceptance is committed, `client` reports ACCEPTED or
  an outcome, never ADMITTED or an error.
- `commit_local_state_stays_inside_a_commit`, above.

All nine hold. Native and TLC agree on 137 states and every verdict ([Agreement
check](#agreement-check)); the graph has 636 edges and depth 7. `effects` holds at most three
callbacks, and the Model reaches three: `accept → respond → close_workflow → respond` queues
ACCEPT, RESPOND and the trailing response's ABORT. A fourth would be a step failure. The planned
bound of four would unroll `commit` past what TLC's default 512 MB heap parses.

### Where the code differs from the plan

The plan was revised twice, but in each case below the server code differs from it, and the Model
follows the code:

- **The Update API admits over `effect.Immediate`** (`updateworkflow/api.go:167`) and never on a
  closed run (`:121`). `admit(immediate)` keeps both forms of the package call. The buffered
  admission and its rollback are package paths, and so is closed-store admission.
- **`AbortAccepted` runs only on a closed store** (`api.go:487`). The scenarios therefore close
  the workflow before `abort_accepted`, as in
  `Sent → accept → close_workflow → abort_accepted → clear → rollback`.
- **`Registry.Abort` runs between transactions**, except inside `forceTerminateWorkflow`, which
  `force_terminate` models.
- Line drift from the plan: `AbortAccepted` is at `api.go:488` (planned `:483`), `effects.Cancel`
  at `:703` (planned `:698` and `:702`), and the `Clear` defer at `context.go:900` (planned `:898`).

### What the Model shows about the server

- **Current server behaviour, pinned as such: the persistence-error trace leaves a waiter
  hanging.** `Clear` skips the provisionally aborted Update (`abort_reason.go:48`), and the
  rollback restores Sent on a handle that no registry holds. Neither future is set, so `client`
  stays ADMITTED. A waiter for ACCEPTED or COMPLETED gets ADMITTED at its soft timeout, or a
  context error at its deadline, and no caller cleanup wakes it. A cleared Sent Update, by
  contrast, returns `AbortedByServerErr` at once and is retried. The Codex review of fn-332.2
  confirmed this in production. The scenario
  `a_persistence_error_leaves_the_aborted_acceptance_detached_in_sent` pins it and changes if the
  server is fixed, for example by rolling back before the registry aborts.
- **A size-limit termination ends with an abort failure.** On the force-terminate path, an
  acceptance that is never persisted ends Aborted, with `AcceptedUpdateCompletedWorkflowFailure`
  and no durable acceptance event.
- **An aborted Update stays in the registry.** `Registry.Abort` and an aborting commit do not
  call `onComplete`, so the Update stays resident until `Clear`. A second `admit` finds it and
  changes nothing.
- **A rejection reads as COMPLETED** with the rejection failure, not REJECTED, because
  `WaitLifecycleStage` checks the outcome future first (`:174`).
- **A cleared accepted Update keeps reporting ACCEPTED** (`:189`, `:230` fall through on
  `registryClearedErr`).

### Scenarios and mutants

`tests_update.py` holds the 21 named paths that [`conformance/update`](conformance/update/README.md)
drives against the package; package-only ones are marked. The state enum is `Phase`, not the
server's `state`: the generated Go package has a `State` type of its own, and the generator
refuses a Model enum of that name (`GO:name_collision`).
`python-checks/tests/scenarios.rs` runs them in the `regression` group.
`python-checks/tests/mutants.rs` seeds seven mutants, each one exact edit of `update.py`. Every
mutant's graph differs from the healthy one, each refutes a claim or fails a scenario, and both
are pinned:

| Mutant | refuted claims | failed scenarios |
| --- | --- | --- |
| `unguarded-rollback` | `settled_is_final` | `a_size_limit_termination_aborts_an_unpersisted_acceptance` |
| `reversed-commit` | none | `accept_and_respond_commit_in_registration_order`, `accept_then_abort_accepted_commit_a_failure`, `a_trailing_response_after_close_queues_three_callbacks` |
| `immediate-abort-accepted` | none | `accept_then_abort_accepted_commit_a_failure`, `a_persistence_error_leaves_the_aborted_acceptance_detached_in_sent` |
| `clear-aborts-provisionally-aborted` | `clear_skips_a_settled_or_provisionally_aborted_update`, `a_cleared_update_reports_aborted_by_server_unless_accepted` | `a_persistence_error_leaves_the_aborted_acceptance_detached_in_sent` |
| `swapped-close-errors` (WorkflowCompleted and WorkflowContinuing errors swapped) | `an_abort_reports_its_reason_state_matrix_entry`, `a_terminated_update_reports_its_reason_state_matrix_entry` | four: closed-store admission and acceptance, and the two Sent-update aborts |
| `cleared-update-keeps-its-stage` (a cleared Sent Update still reports ADMITTED) | `a_cleared_update_reports_aborted_by_server_unless_accepted`, `an_abort_reports_its_reason_state_matrix_entry` | `clearing_a_sent_update_aborts_it_by_server`, `a_failed_task_aborts_an_unsent_update_by_server` |
| `acceptance-written-twice` (each committed acceptance writes two events) | `acceptance_is_written_once` | seven scenarios that commit an acceptance |

`reversed-commit` changes no claim's verdict. The order of its facts, and the end state of the
three-callback trace, tell it apart.

### Not modelled

Several Updates, or a second registry lifetime (send order, `Clear` across ids); the in-flight,
size and total limits and `checkLimits`; the continue-as-new suggestion; `AttachCallbacks` and
the pending callbacks; `TryResurrect`; `RejectUnprocessed`; `Find`'s store-built completed
handle; request validation; blocking waits and their timeouts; the transaction-size
termination after a failed persist (`api.go:715-739`); Lean.
