"""The protocol's discriminating traces.

The regression group runs on the project's default World: two attempts, one-tick
ScheduleToStart and StartToClose, no global or heartbeat deadline. The `heartbeat` group needs
a heartbeat deadline with no competing attempt or global one:
`umpire test --group heartbeat --world maximum_attempts=2 --world schedule_to_start=none
--world start_to_close=none --world schedule_to_close=none --world heartbeat_timeout=1`. The
`deadlines` group needs both a StartToClose and a shorter Heartbeat deadline:
`umpire test --group deadlines --world maximum_attempts=3 --world schedule_to_start=none
--world start_to_close=3 --world schedule_to_close=none --world heartbeat_timeout=2`.
"""

from umpire import Rejection, emits, group, rejects, scenario

from protocol import Expired, Failure, Lifecycle, Protocol, Terminal, TimeoutType


@scenario(
    start=Protocol(
        lifecycle=Lifecycle.QUEUED,
        attempt=1,
        cancellation_pending=False,
        terminal_outcome=Terminal.NONE,
        retained_failure=Failure.NONE,
        queued_budget=1,
        attempt_budget=None,
        execution_budget=None,
        heartbeat_budget=None,
    )
)
def a_pending_retryable_failure_closes_failed_without_retry(p: Protocol):
    p.poll(attempt=1)
    p.request_cancel()
    p.respond_failed(retryable=True, attempt=1)
    assert p.terminal_outcome == Terminal.FAILED
    assert p.retained_failure == Failure.RETRYABLE_WORKER
    assert p.attempt == 1


@scenario(
    start=Protocol(
        lifecycle=Lifecycle.QUEUED,
        attempt=1,
        cancellation_pending=False,
        terminal_outcome=Terminal.NONE,
        retained_failure=Failure.NONE,
        queued_budget=1,
        attempt_budget=None,
        execution_budget=None,
        heartbeat_budget=None,
    )
)
def a_pending_start_to_close_expiry_times_out(p: Protocol):
    p.poll(attempt=1)
    p.request_cancel()
    assert emits(p.tick, Expired(timeout=TimeoutType.START_TO_CLOSE))
    assert p.terminal_outcome == Terminal.TIMED_OUT
    assert p.retained_failure == Failure.START_TO_CLOSE
    assert p.attempt == 1


@group("heartbeat")
@scenario(
    start=Protocol(
        lifecycle=Lifecycle.QUEUED,
        attempt=1,
        cancellation_pending=False,
        terminal_outcome=Terminal.NONE,
        retained_failure=Failure.NONE,
        queued_budget=None,
        attempt_budget=None,
        execution_budget=None,
        heartbeat_budget=None,
    )
)
def a_pending_heartbeat_expiry_times_out(p: Protocol):
    p.poll(attempt=1)
    p.request_cancel()
    assert emits(p.tick, Expired(timeout=TimeoutType.HEARTBEAT))
    assert p.terminal_outcome == Terminal.TIMED_OUT
    assert p.retained_failure == Failure.HEARTBEAT
    assert p.attempt == 1


@scenario(
    start=Protocol(
        lifecycle=Lifecycle.QUEUED,
        attempt=1,
        cancellation_pending=False,
        terminal_outcome=Terminal.NONE,
        retained_failure=Failure.NONE,
        queued_budget=1,
        attempt_budget=None,
        execution_budget=None,
        heartbeat_budget=None,
    )
)
def an_acknowledged_cancel_closes_canceled(p: Protocol):
    p.poll(attempt=1)
    p.request_cancel()
    assert rejects(p.respond_canceled(attempt=2), Rejection.NOT_FOUND)
    p.respond_canceled(attempt=1)
    assert p.terminal_outcome == Terminal.CANCELED
    assert p.retained_failure == Failure.NONE


@scenario(
    start=Protocol(
        lifecycle=Lifecycle.QUEUED,
        attempt=1,
        cancellation_pending=False,
        terminal_outcome=Terminal.NONE,
        retained_failure=Failure.NONE,
        queued_budget=1,
        attempt_budget=None,
        execution_budget=None,
        heartbeat_budget=None,
    )
)
def a_late_answer_from_an_earlier_attempt_is_not_found(p: Protocol):
    p.poll(attempt=1)
    p.tick()
    p.poll(attempt=2)
    assert rejects(p.respond_completed(attempt=1), Rejection.NOT_FOUND)
    assert rejects(p.respond_failed(retryable=False, attempt=1), Rejection.NOT_FOUND)
    p.respond_completed(attempt=2)
    assert p.terminal_outcome == Terminal.COMPLETED
    assert p.retained_failure == Failure.START_TO_CLOSE


@group("heartbeat")
@scenario(
    start=Protocol(
        lifecycle=Lifecycle.QUEUED,
        attempt=1,
        cancellation_pending=False,
        terminal_outcome=Terminal.NONE,
        retained_failure=Failure.NONE,
        queued_budget=None,
        attempt_budget=None,
        execution_budget=None,
        heartbeat_budget=None,
    )
)
def a_late_heartbeat_from_a_timed_out_attempt_is_not_found(p: Protocol):
    p.poll(attempt=1)
    p.tick()
    assert p.retained_failure == Failure.HEARTBEAT
    p.poll(attempt=2)
    assert rejects(p.record_heartbeat(attempt=1), Rejection.NOT_FOUND)
    p.record_heartbeat(attempt=2)
    assert p.lifecycle == Lifecycle.EXECUTING
    assert p.attempt == 2
    assert p.heartbeat_budget == 1


@group("deadlines")
@scenario(
    start=Protocol(
        lifecycle=Lifecycle.QUEUED,
        attempt=1,
        cancellation_pending=False,
        terminal_outcome=Terminal.NONE,
        retained_failure=Failure.NONE,
        queued_budget=None,
        attempt_budget=None,
        execution_budget=None,
        heartbeat_budget=None,
    )
)
def a_missed_heartbeat_expires_before_start_to_close(p: Protocol):
    p.poll(attempt=1)
    assert emits(p.tick)
    assert emits(p.tick, Expired(timeout=TimeoutType.HEARTBEAT))
    assert p.retained_failure == Failure.HEARTBEAT
    assert p.attempt == 2


@group("deadlines")
@scenario(
    start=Protocol(
        lifecycle=Lifecycle.QUEUED,
        attempt=1,
        cancellation_pending=False,
        terminal_outcome=Terminal.NONE,
        retained_failure=Failure.NONE,
        queued_budget=None,
        attempt_budget=None,
        execution_budget=None,
        heartbeat_budget=None,
    )
)
def a_heartbeating_attempt_expires_start_to_close(p: Protocol):
    p.poll(attempt=1)
    p.tick()
    p.record_heartbeat(attempt=1)
    p.tick()
    p.record_heartbeat(attempt=1)
    assert emits(p.tick, Expired(timeout=TimeoutType.START_TO_CLOSE))
    assert p.retained_failure == Failure.START_TO_CLOSE
    assert p.attempt == 2


@group("deadlines")
@scenario(
    start=Protocol(
        lifecycle=Lifecycle.QUEUED,
        attempt=1,
        cancellation_pending=False,
        terminal_outcome=Terminal.NONE,
        retained_failure=Failure.NONE,
        queued_budget=None,
        attempt_budget=None,
        execution_budget=None,
        heartbeat_budget=None,
    )
)
def a_simultaneous_expiry_is_start_to_close_by_priority(p: Protocol):
    p.poll(attempt=1)
    p.tick()
    p.record_heartbeat(attempt=1)
    p.tick()
    assert p.attempt_budget == 1
    assert p.heartbeat_budget == 1
    assert emits(p.tick, Expired(timeout=TimeoutType.START_TO_CLOSE))
    assert p.retained_failure == Failure.START_TO_CLOSE
    assert p.attempt == 2
