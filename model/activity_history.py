# The Activity log realization: how a recorded Workflow Event History shows one Activity.
# `python-checks/src/history.rs` flattens the History JSON into the objects below; the `state`
# of each is what its event type asserts, not a read of the server. See
# `python-checks/testdata/history/README.md`.
from umpire import (
    LogRealization,
    Method,
    Projection,
    bound,
    projection,
    start,
    step,
)

from activity import Activity


class ActivityHistory(LogRealization, model=Activity, key="activity", event="event"):
    """One run per scheduled event id, its objects in the History's event order."""

    state: Projection = projection(
        "state",
        {
            "phase": Activity.phase,
            "attempt": Activity.attempt,
            "cancel_requested": Activity.cancel_requested,
            "schedule_to_start_remaining": Activity.schedule_to_start_remaining,
            "start_to_close_remaining": Activity.start_to_close_remaining,
            "schedule_to_close_remaining": Activity.schedule_to_close_remaining,
            "heartbeat_remaining": Activity.heartbeat_remaining,
        },
    )

    scheduled: Method = start("scheduled", state="state")
    started: Method = step(
        "started", Activity.poll(attempt=bound("attempt")), state="state"
    )
    completed: Method = step(
        "completed", Activity.respond_completed(attempt=bound("attempt")), state="state"
    )
    failed: Method = step(
        "failed",
        Activity.respond_failed(retryable=bound("retryable"), attempt=bound("attempt")),
        state="state",
    )
