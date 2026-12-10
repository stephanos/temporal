# Temporal Python Models

One Umpire Python project for the Temporal consumer, so its Models share `lib/`:

- `activity.py`: the feature activity Model, ported from `../feature/activity/model.rs`.
- `lib/countdown.py`, `lib/closable.py`: countdown mechanics and closure laws, with no actors,
  World or Model.
- `tests_activity.py`: scenarios and a search on the default World.

From the workspace root, with the sibling framework checkout:

```sh
mise -C umpire exec -- cargo run -p umpire-cli -- check explore native temporal/model/python
UMPIRE_BACKENDS=require mise -C umpire exec -- cargo run -p umpire-cli -- check explore tlc temporal/model/python
mise -C umpire exec -- cargo run -p umpire-cli -- test temporal/model/python
```

`--world FIELD=VALUE` overrides the default World in `pyproject.toml` (three attempts, one-tick
ScheduleToStart and StartToClose, no global or heartbeat deadline), for example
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
instead. For the current attempt they state the same one-step result; the precondition already
enables that entry in every trigger state.

## Omitted

- **Facts.** The Rust `Tick` emits exactly one `ExpiredDeadline` fact (ScheduleToStart,
  StartToClose, ScheduleToClose or Heartbeat) naming the selected expiry. The Python subset has no
  facts (`emit(...)` is `UMP320`), so this Model records no trigger and the StartToClose and
  Heartbeat expiries are one branch.

## Counts

`umpire check explore native` and `check explore tlc` (`UMPIRE_BACKENDS=require`) agree on
every World below: same outcome, all 20 claims hold, TLC distinct states equal the reached
states. "Rust" is the Model before the late-answer decision, whose graph equals the Rust
Model's; "now" adds the stale answers. Timeouts are ScheduleToStart, StartToClose,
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
