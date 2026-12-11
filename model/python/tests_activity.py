"""The activity's scenarios and searches on the project's default World.

That World has three attempts, one-tick ScheduleToStart and StartToClose, and no global or
heartbeat deadline; the exact states below assume it.
"""

from umpire import Rejection, find, path, rejects, scenario

from activity import Activity, Phase


@scenario(
    start=Activity(
        phase=Phase.SCHEDULED,
        attempt=1,
        cancel_requested=False,
        schedule_to_start_remaining=1,
        start_to_close_remaining=None,
        schedule_to_close_remaining=None,
        heartbeat_remaining=None,
    )
)
def a_local_timeout_retries_below_the_cap(a: Activity):
    assert rejects(a.poll(attempt=2), Rejection.FAILED_PRECONDITION)
    a.poll(attempt=1)
    assert a == Activity(
        phase=Phase.STARTED,
        attempt=1,
        cancel_requested=False,
        schedule_to_start_remaining=None,
        start_to_close_remaining=1,
        schedule_to_close_remaining=None,
        heartbeat_remaining=None,
    )
    a.tick()
    assert a == Activity(
        phase=Phase.SCHEDULED,
        attempt=2,
        cancel_requested=False,
        schedule_to_start_remaining=1,
        start_to_close_remaining=None,
        schedule_to_close_remaining=None,
        heartbeat_remaining=None,
    )


@scenario(
    start=Activity(
        phase=Phase.SCHEDULED,
        attempt=1,
        cancel_requested=False,
        schedule_to_start_remaining=1,
        start_to_close_remaining=None,
        schedule_to_close_remaining=None,
        heartbeat_remaining=None,
    )
)
def a_pending_cancel_closes_on_acknowledgement(a: Activity):
    a.poll(attempt=1)
    a.request_cancel()
    assert a.phase == Phase.STARTED
    assert a.cancel_requested
    assert rejects(a.request_cancel, Rejection.FAILED_PRECONDITION)
    assert rejects(a.respond_canceled(attempt=2), Rejection.NOT_FOUND)
    a.record_heartbeat(attempt=1)
    assert a.cancel_requested
    a.respond_canceled(attempt=1)
    assert a.phase == Phase.CANCELED
    assert not a.cancel_requested
    assert rejects(a.request_cancel, Rejection.NOT_FOUND)
    assert rejects(a.tick)  # disabled: closure clears every budget


@scenario(
    start=Activity(
        phase=Phase.SCHEDULED,
        attempt=1,
        cancel_requested=False,
        schedule_to_start_remaining=1,
        start_to_close_remaining=None,
        schedule_to_close_remaining=None,
        heartbeat_remaining=None,
    )
)
def a_pending_retryable_failure_closes_failed(a: Activity):
    a.poll(attempt=1)
    a.request_cancel()
    a.respond_failed(retryable=True, attempt=1)
    assert a.phase == Phase.FAILED
    assert a.attempt == 1


@scenario(
    start=Activity(
        phase=Phase.SCHEDULED,
        attempt=1,
        cancel_requested=False,
        schedule_to_start_remaining=1,
        start_to_close_remaining=None,
        schedule_to_close_remaining=None,
        heartbeat_remaining=None,
    )
)
def a_scheduled_cancel_closes_at_once(a: Activity):
    a.request_cancel()
    assert a.phase == Phase.CANCELED
    assert a.schedule_to_start_remaining is None


@scenario(
    start=Activity(
        phase=Phase.SCHEDULED,
        attempt=1,
        cancel_requested=False,
        schedule_to_start_remaining=1,
        start_to_close_remaining=None,
        schedule_to_close_remaining=None,
        heartbeat_remaining=None,
    )
)
def a_late_answer_from_an_earlier_attempt_is_not_found(a: Activity):
    a.poll(attempt=1)
    a.tick()
    a.poll(attempt=2)
    assert rejects(a.respond_completed(attempt=1), Rejection.NOT_FOUND)
    assert rejects(a.respond_failed(retryable=False, attempt=1), Rejection.NOT_FOUND)
    assert a == Activity(
        phase=Phase.STARTED,
        attempt=2,
        cancel_requested=False,
        schedule_to_start_remaining=None,
        start_to_close_remaining=1,
        schedule_to_close_remaining=None,
        heartbeat_remaining=None,
    )
    a.respond_completed(attempt=2)
    assert a.phase == Phase.COMPLETED


@scenario(
    start=Activity(
        phase=Phase.SCHEDULED,
        attempt=1,
        cancel_requested=False,
        schedule_to_start_remaining=1,
        start_to_close_remaining=None,
        schedule_to_close_remaining=None,
        heartbeat_remaining=None,
    )
)
def a_late_heartbeat_from_an_earlier_attempt_is_not_found(a: Activity):
    a.poll(attempt=1)
    a.tick()
    a.poll(attempt=2)
    assert rejects(a.record_heartbeat(attempt=1), Rejection.NOT_FOUND)
    assert rejects(a.record_heartbeat(attempt=3), Rejection.NOT_FOUND)
    a.record_heartbeat(attempt=2)
    assert a.phase == Phase.STARTED
    assert a.attempt == 2


def test_waiting_expires_at_the_cap():
    find(
        path[
            Activity.where(phase=Phase.SCHEDULED, attempt=1),
            ...,
            Activity.where(phase=Phase.SCHEDULED, attempt=3),
            Activity.tick,
            Activity.where(phase=Phase.TIMED_OUT, attempt=3),
        ]
    )
