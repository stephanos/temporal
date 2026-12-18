"""Temporal's activity deadlines: their names, the fact an expiry emits and its priority.

Both Models import the fact and the enum from here, so a refinement's facts correspond by
construction. Bundling the four budgets with their tick, clear and laws (a `DeadlineSet`) waits
for Components (fn-328): a library function may not assign through a parameter.
"""

from enum import Enum, auto

from umpire import Fact

from stdlib import countdown


class TimeoutType(Enum):
    """Temporal's `TimeoutType`, without its unspecified member, in Rust's order."""

    SCHEDULE_TO_START = auto()
    START_TO_CLOSE = auto()
    SCHEDULE_TO_CLOSE = auto()
    HEARTBEAT = auto()


class Expired(Fact):
    """The one deadline a Tick expires."""

    timeout: TimeoutType


def expiring(
    schedule_to_close: int | None,
    start_to_close: int | None,
    heartbeat: int | None,
    schedule_to_start: int | None,
) -> TimeoutType | None:
    """The expired budget that decides, by priority: ScheduleToClose, StartToClose, Heartbeat,
    then ScheduleToStart; `None` when none has expired."""
    if countdown.expired(schedule_to_close):
        return TimeoutType.SCHEDULE_TO_CLOSE
    if countdown.expired(start_to_close):
        return TimeoutType.START_TO_CLOSE
    if countdown.expired(heartbeat):
        return TimeoutType.HEARTBEAT
    if countdown.expired(schedule_to_start):
        return TimeoutType.SCHEDULE_TO_START
    return None
