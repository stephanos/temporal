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
| `Worker::RespondCompleted` | `Worker.respond_completed` |
| `Worker::RespondFailed { retryable }` | `Worker.respond_failed(retryable)` |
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

Rust disables a step by falling through; Python disables only by a leading precondition. So
`poll` and `respond_canceled` state the union of their accepting and rejecting cases as the
precondition (`self.phase == Phase.SCHEDULED or self.stale(attempt)`), and the Worker actions
carry `# noqa: UMP313` because their preconditions are intended.

## Omitted and deferred

- **Facts.** The Rust `Tick` emits exactly one `ExpiredDeadline` fact (ScheduleToStart,
  StartToClose, ScheduleToClose or Heartbeat) naming the selected expiry. The Python subset has no
  facts (`emit(...)` is `UMP320`), so this Model records no trigger and the StartToClose and
  Heartbeat expiries are one branch.
- **Progress claims needing exact-input scopes.** Five one-step claims admit `respond_failed`
  with one `retryable` value only. The Python subset refuses exact-input selectors (`UMP320`), and
  admitting both values would change their meaning, so they are deferred until the selector form
  lands. Their intended form:

  ```python
  @property
  def running_without_cancel(self) -> bool:
      return self.phase == Phase.STARTED and not self.cancel_requested

  @progress(assuming=only(respond_failed(retryable=True)))
  def pending_retryable_failure_fails(self):
      if self.pending_cancel:
          eventually(self.phase == Phase.FAILED, within=1)

  @progress(assuming=only(respond_failed(retryable=False)))
  def pending_nonretryable_failure_fails(self):
      if self.pending_cancel:
          eventually(self.phase == Phase.FAILED, within=1)

  @progress(assuming=only(respond_failed(retryable=True)))
  def ordinary_retry_rearms(self):
      if self.running_without_cancel and self.attempt < World.maximum_attempts:
          eventually(self.phase == Phase.SCHEDULED, within=1)

  @progress(assuming=only(respond_failed(retryable=True)))
  def ordinary_retry_at_cap_fails(self):
      if self.running_without_cancel and self.attempt == World.maximum_attempts:
          eventually(self.phase == Phase.FAILED, within=1)

  @progress(assuming=only(respond_failed(retryable=False)))
  def ordinary_nonretryable_failure_fails(self):
      if self.running_without_cancel:
          eventually(self.phase == Phase.FAILED, within=1)
  ```

The default World explores 21 states, 96 emitted choices from 252 evaluations, 156 disabled and
depth six, as the Rust Model does; the 15 claims hold and the five state invariants are inductive.
