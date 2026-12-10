# Temporal Python Models

One Umpire Python project for the Temporal consumer, so its Models share `lib/`:

- `activity.py`: the feature activity Model, ported from `../feature/activity/model.rs`.
- `protocol.py`: the standalone activity protocol Model, ported from
  `../shared/protocol/activity/model.rs`. It is authored from the pinned API, not from the
  feature Model.
- `lib/countdown.py`, `lib/closable.py`: countdown mechanics and closure laws, with no actors,
  World or Model.
- `tests_activity.py`, `tests_protocol.py`: scenarios and a search on each Model's default World.

From the workspace root, with the sibling framework checkout:

```sh
mise -C umpire exec -- cargo run -p umpire-cli -- check explore native temporal/model/python
UMPIRE_BACKENDS=require mise -C umpire exec -- cargo run -p umpire-cli -- check explore tlc temporal/model/python
mise -C umpire exec -- cargo run -p umpire-cli -- test temporal/model/python
```

`--world FIELD=VALUE` overrides a Model's default World in `pyproject.toml` (Activity: three
attempts; Protocol: two; both with one-tick ScheduleToStart and StartToClose and no global or
heartbeat deadline), for example
`--world schedule_to_close=3`. `none` is an absent deadline.

## Correspondence with the Rust Model

Actions take the server's RPC-aligned names. Delivery is the server's own step, so `poll` is a
`Matching` System action; worker replies and heartbeats are Client actions of `Worker`.

| Rust | Python |
| --- | --- |
| `Client::Cancel` | `Caller.request_cancel` (`RequestCancelActivityExecution`) |
| `Worker::Poll(u8)` | `Matching.poll(attempt)` (`PollActivityTaskQueue`); the domain reads `World.maximum_attempts` |
| `Worker::RespondCompleted` | `Worker.respond_completed(attempt)` |
| `Worker::RespondFailed { retryable }` | `Worker.respond_failed(retryable, attempt)` |
| `Worker::Heartbeat` | `Worker.record_heartbeat` (`RecordActivityTaskHeartbeat`) |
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

A task token names one attempt, so `respond_completed` and `respond_failed` take an `attempt`
input, as `respond_canceled` does: an answer from another attempt of an open activity is
rejected with `NOT_FOUND` and changes nothing. The Rust Model has no such input, so this is a
deliberate difference from its graph. Reached states are unchanged. Every added edge is a
`NOT_FOUND` self-loop of `respond_completed(attempt=k)` or `respond_failed(retryable=r,
attempt=k)` from an open (Scheduled or Started) state whose attempt is not `k`: three catalog
entries times `maximum_attempts - 1` stale values per open state. Accepting edges are the Rust
ones, now labelled with the current attempt. `a_late_answer_from_an_earlier_attempt_is_not_found`
in `tests_activity.py` shows a late attempt-1 completion and failure rejected while attempt 2
runs.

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

Not modelled, left for the realization (fn-326): an answer naming a future attempt of an open
activity is rejected `NOT_FOUND` here like a past one, and an answer to a closed activity is
disabled (no edge) rather than rejected. The server's actual responses to both decide whether
the Models need another rejection.

## Omitted

- **Facts.** The Rust `Tick` emits exactly one `ExpiredDeadline` fact (ScheduleToStart,
  StartToClose, ScheduleToClose or Heartbeat) naming the selected expiry. The Python subset has no
  facts (`emit(...)` is `UMP320`), so this Model records no trigger and the StartToClose and
  Heartbeat expiries are one branch.

## Activity counts

One-off evidence, not pinned: the agreement check below pins four of these Worlds. On
2026-12-10, `umpire check explore native` and `check explore tlc` (`UMPIRE_BACKENDS=require`)
agreed on every World below: same outcome, all 21 claims hold, and TLC's distinct states
equal the reached states. "Rust" is the Model before the late-answer decision, whose graph
equals the Rust Model's; "now" adds the stale answers. Timeouts are ScheduleToStart, StartToClose,
ScheduleToClose, Heartbeat (`-` absent).

| World | max | timeouts | states | edges (Rust) | edges (now) | depth |
| --- | --- | --- | --- | --- | --- | --- |
| default | 3 | 1,1,-,- | 21 | 96 | 150 | 6 |
| absent | 3 | -,-,-,- | 18 | 84 | 138 | 6 |
| s2s3 | 3 | 3,-,-,- | 27 | 132 | 222 | 7 |
| stc3 | 3 | -,3,-,- | 33 | 219 | 345 | 8 |
| s2c3 | 3 | -,-,3,- | 39 | 264 | 426 | 8 |
| hb3 | 3 | -,-,-,3 | 33 | 219 | 345 | 8 |
| stc1_s2c1_hb1 | 3 | -,1,1,1 | 21 | 96 | 150 | 6 |
| stc1_hb1 | 3 | -,1,-,1 | 21 | 93 | 147 | 6 |
| all1_max1 | 1 | 1,1,1,1 | 7 | 20 | 20 | 2 |
| all2 | 3 | 2,2,2,2 | 44 | 320 | 512 | 8 |
| all3 | 3 | 3,3,3,3 | 87 | 747 | 1197 | 9 |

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
| `Worker::Heartbeat` | `Worker.record_heartbeat` |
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
`local_expiry_priority_retains_its_cause` becomes the property `due`, the cause the next Tick
selects: the first budget at one in priority order.

The World admits each present timeout from one to three ticks (`between(1, MAX_TICKS)`), so
a present-zero budget is refused by the World bounds, and an absent timeout (`none`) stays
distinct from any present value.

Deferred:

- **Facts.** The Rust `Tick` returns an `Expired` fact. Without `emit`, the selected cause is
  visible only in `retained_failure`, which the Rust Model also records.
- **`view.rs`.** The public projection is not Model logic. The refinement relation is
  full-state, so no view is ported; an `ObservableModel` view can follow once fn-287.5 lands.
- **`RawStart::into_effective`.** The raw-request defaults (the standalone waiting default,
  refusing an absent StartToClose together with an absent ScheduleToClose) belong to the
  realization (fn-326). The World here is the effective parameters.

`tests_protocol.py` runs the README's three minimal discriminators (a pending retryable
failure closes Failed without retry; pending StartToClose and Heartbeat expiries close
TimedOut with their cause), the acknowledgement trace, and a late attempt-1 answer rejected
while attempt 2 runs. The Heartbeat trace needs its own World and runs in the `heartbeat`
group (the command is in the file's docstring).

## Protocol counts

One-off evidence, not pinned: the agreement check pins four of these Worlds. Native and TLC
agreed as for the Activity Model; all 17 claims hold on every World. "Rust" is
the Model without the late-answer input, whose counts equal the Rust fixtures in
`../shared/protocol/activity/expected/worlds.txt.snap`. Each added edge is again a `NOT_FOUND`
self-loop of a stale `respond_completed` or `respond_failed`.

| World | max | timeouts | states | edges (Rust) | edges (now) | depth |
| --- | --- | --- | --- | --- | --- | --- |
| 00 | 1 | 1,1,-,- | 9 | 22 | 22 | 2 |
| 01 | 3 | 1,1,-,- | 37 | 162 | 252 | 6 |
| 02 | 3 | -,-,-,- | 21 | 87 | 141 | 6 |
| 03 (default) | 2 | 1,1,-,- | 23 | 80 | 107 | 4 |
| 04 | 1 | -,-,3,- | 14 | 53 | 53 | 4 |
| 05 | 3 | -,-,-,2 | 44 | 259 | 409 | 8 |
| 06 | 3 | 3,3,3,3 | 90 | 750 | 1200 | 9 |
| 07 | 2 | 1,1,1,1 | 16 | 54 | 72 | 4 |
| 08 | 2 | -,2,-,2 | 33 | 177 | 240 | 7 |
| 09 | 3 | 3,1,3,- | 69 | 442 | 724 | 7 |
| 10 | 2 | -,3,3,2 | 59 | 372 | 507 | 8 |
| 11 | 3 | 2,-,-,- | 27 | 114 | 186 | 6 |

## Agreement check

`../python-checks` is a small Cargo crate with its own workspace that depends only on the
sibling framework's current crates. For each Model and World below it lowers the Model with
the project's `lib/`, passes `validate()`, and pins the interpreter's reached states, edges and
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
| Activity | 3/1,1,none,none (default) | 21 | 150 | 96 |
| Activity | 3/3,3,3,3 | 87 | 1197 | 747 |
| Activity | 3/3,1,3,none | 45 | 504 | 306 |
| Activity | 3/none,none,none,2 | 27 | 246 | 156 |
| Protocol | 2/1,1,none,none (default) | 23 | 107 | 80 |
| Protocol | 3/3,3,3,3 | 90 | 1200 | 750 |
| Protocol | 2/none,3,3,2 | 59 | 507 | 372 |
| Protocol | 3/3,1,3,none | 69 | 724 | 442 |

A World is `maximum_attempts/schedule_to_start,start_to_close,schedule_to_close,heartbeat_timeout`.
States are the same with and without the stale answers.
