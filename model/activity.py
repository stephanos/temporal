"""One activity's lifecycle: bounded retries, four optional deadlines, cooperative cancellation.

A successful Start establishes Scheduled at attempt one outside this graph. Terminal steps clear
every budget and the pending cancellation bit.
"""

from enum import Enum, auto

from umpire import (
    Client,
    Model,
    Rejection,
    Scope,
    System,
    action,
    before,
    between,
    emit,
    eventually,
    fair,
    invariant,
    only,
    outcome,
    progress,
)

from stdlib import closable, countdown, deadlines
from stdlib.deadlines import Expired, TimeoutType

MAX_ATTEMPTS = 3
MAX_TICKS = 3


class Phase(Enum):
    SCHEDULED = auto()
    STARTED = auto()
    COMPLETED = auto()
    FAILED = auto()
    CANCELED = auto()
    TIMED_OUT = auto()


CLOSED = frozenset({Phase.COMPLETED, Phase.FAILED, Phase.CANCELED, Phase.TIMED_OUT})


class World:
    """Fixed retry, timeout and cancellation policy; `None` is an absent deadline."""

    maximum_attempts: int = between(1, MAX_ATTEMPTS)
    schedule_to_start: int | None = between(1, MAX_TICKS)
    start_to_close: int | None = between(1, MAX_TICKS)
    schedule_to_close: int | None = between(1, MAX_TICKS)
    heartbeat_timeout: int | None = between(1, MAX_TICKS)


class Caller(Client): ...


class Matching(System): ...


class Worker(Client): ...


class Deadline(System): ...


class Activity(Model, world=World):
    phase: Phase = Phase.SCHEDULED
    attempt: int = between(1, MAX_ATTEMPTS, starts=1)
    cancel_requested: bool = False
    # Waiting budget, armed initially and on retry.
    schedule_to_start_remaining: int | None = between(
        0, MAX_TICKS, starts=World.schedule_to_start
    )
    # Running budget, armed on delivery.
    start_to_close_remaining: int | None = between(0, MAX_TICKS, starts=None)
    # Global budget spanning every attempt, never replenished.
    schedule_to_close_remaining: int | None = between(
        0, MAX_TICKS, starts=World.schedule_to_close
    )
    # Running budget reset by heartbeats.
    heartbeat_remaining: int | None = between(0, MAX_TICKS, starts=None)

    @action(Caller)
    def request_cancel(self):
        """A fresh distinct cancellation intent; request-ID replay is unspecified."""
        if self.closed:
            raise Rejection.NOT_FOUND
        if self.cancel_requested:
            raise Rejection.FAILED_PRECONDITION

        if self.phase == Phase.STARTED:
            self.cancel_requested = True
        else:
            self.phase = Phase.CANCELED
            self.clear_terminal()
        assert self.started_cancel_pends, "started cancel is pending"

    @action(Matching)
    def poll(self, attempt: int = between(1, World.maximum_attempts)):
        """Deliver the scheduled activity to a worker at the selected attempt."""
        assert self.phase == Phase.SCHEDULED or self.stale(attempt)
        if attempt != self.attempt:
            raise Rejection.FAILED_PRECONDITION

        self.phase = Phase.STARTED
        self.schedule_to_start_remaining = None
        self.start_to_close_remaining = countdown.arm(World.start_to_close)
        self.heartbeat_remaining = countdown.arm(World.heartbeat_timeout)

    @action(Worker)
    def respond_completed(self, attempt: int = between(1, World.maximum_attempts)):
        """Complete the running attempt; a late answer from another attempt is not found."""
        assert self.phase == Phase.STARTED or self.stale(attempt)  # noqa: UMP313
        if attempt != self.attempt:
            raise Rejection.NOT_FOUND

        self.phase = Phase.COMPLETED
        self.clear_terminal()

    @action(Worker)
    def respond_failed(
        self, retryable: bool, attempt: int = between(1, World.maximum_attempts)
    ):
        """Fail the running attempt, allowing retry when policy permits."""
        assert self.phase == Phase.STARTED or self.stale(attempt)  # noqa: UMP313
        if attempt != self.attempt:
            raise Rejection.NOT_FOUND

        if retryable and self.cancel_requested:
            self.fail()
        elif retryable and self.attempt < World.maximum_attempts:
            self.retry()
        else:
            self.fail()
        assert not (retryable and before(self).pending_cancel) or (
            self.phase == Phase.FAILED
        ), "pending retryable failure fails"
        assert not (not retryable and before(self).pending_cancel) or (
            self.phase == Phase.FAILED
        ), "pending nonretryable failure fails"
        assert not (
            retryable
            and before(self).running_without_cancel
            and before(self).attempt < World.maximum_attempts
        ) or (self.phase == Phase.SCHEDULED), "ordinary retry rearms"
        assert not (
            retryable
            and before(self).running_without_cancel
            and before(self).attempt == World.maximum_attempts
        ) or (self.phase == Phase.FAILED), "ordinary retry at cap fails"
        assert not (not retryable and before(self).running_without_cancel) or (
            self.phase == Phase.FAILED
        ), "ordinary nonretryable failure fails"

    @action(Worker)
    def record_heartbeat(self, attempt: int = between(1, World.maximum_attempts)):
        """Reset the heartbeat budget; the response reports the existing pending bit.

        A heartbeat from another attempt is not found.
        """
        assert self.phase == Phase.STARTED or self.stale(attempt)  # noqa: UMP313
        if attempt != self.attempt:
            raise Rejection.NOT_FOUND

        self.heartbeat_remaining = countdown.arm(World.heartbeat_timeout)
        assert self.only_heartbeat_reset, "heartbeat preserves attempt and global"

    @action(Worker)
    def respond_canceled(self, attempt: int = between(1, World.maximum_attempts)):
        """Acknowledge pending cancellation for this attempt."""
        assert self.pending_cancel or self.stale(attempt)  # noqa: UMP313
        if attempt != self.attempt:
            raise Rejection.NOT_FOUND

        self.phase = Phase.CANCELED
        self.clear_terminal()

    @action(Deadline)
    def tick(self):
        """Decrement every live budget once and select the highest-priority expiry."""
        assert not self.closed
        assert self.armed
        self.decrement()
        expiry = deadlines.expiring(
            schedule_to_close=self.schedule_to_close_remaining,
            start_to_close=self.start_to_close_remaining,
            heartbeat=self.heartbeat_remaining,
            schedule_to_start=self.schedule_to_start_remaining,
        )
        if expiry == TimeoutType.SCHEDULE_TO_CLOSE:
            self.time_out()
        elif expiry == TimeoutType.START_TO_CLOSE or expiry == TimeoutType.HEARTBEAT:
            self.time_out_attempt()
        elif expiry == TimeoutType.SCHEDULE_TO_START:
            self.time_out()
        if expiry is not None:
            emit(Expired(timeout=expiry))
        assert not before(self).closed, "tick descends and expires"
        assert self.closed or countdown.descends(
            self.schedule_to_close_remaining, before(self).schedule_to_close_remaining
        ), "tick descends and expires"
        assert (
            not countdown.expired(
                countdown.tick(before(self).schedule_to_close_remaining)
            )
            or self.phase == Phase.TIMED_OUT
        ), "tick descends and expires"
        assert self.countdowns_decremented, "countdowns decrement"
        assert self.follows_priority, "tick priority"

    @property
    def closed(self) -> bool:
        return self.phase in CLOSED

    @property
    def armed(self) -> bool:
        return (
            countdown.armed(self.schedule_to_start_remaining)
            or countdown.armed(self.start_to_close_remaining)
            or countdown.armed(self.schedule_to_close_remaining)
            or countdown.armed(self.heartbeat_remaining)
        )

    @property
    def pending_cancel(self) -> bool:
        return self.phase == Phase.STARTED and self.cancel_requested

    @property
    def running_without_cancel(self) -> bool:
        return self.phase == Phase.STARTED and not self.cancel_requested

    @property
    def only_heartbeat_reset(self) -> bool:
        """Still started, with only the heartbeat budget rearmed."""
        return (
            self.phase == Phase.STARTED
            and self.attempt == before(self).attempt
            and self.cancel_requested == before(self).cancel_requested
            and self.schedule_to_start_remaining
            == before(self).schedule_to_start_remaining
            and self.start_to_close_remaining == before(self).start_to_close_remaining
            and self.schedule_to_close_remaining
            == before(self).schedule_to_close_remaining
            and self.heartbeat_remaining == countdown.arm(World.heartbeat_timeout)
        )

    @property
    def started_cancel_pends(self) -> bool:
        """A Cancel of a running attempt without a pending intent records one and stays Started."""
        if before(self).phase == Phase.STARTED and not before(self).cancel_requested:
            return self.phase == Phase.STARTED and self.cancel_requested
        return True

    @property
    def countdowns_decremented(self) -> bool:
        """A retrying Tick rearms the next attempt, any other live Tick decrements every budget."""
        if before(self).phase == Phase.STARTED and self.phase == Phase.SCHEDULED:
            return (
                not before(self).cancel_requested
                and before(self).attempt < World.maximum_attempts
                and self.attempt == before(self).attempt + 1
                and not self.cancel_requested
                and self.schedule_to_start_remaining
                == countdown.arm(World.schedule_to_start)
                and self.start_to_close_remaining is None
                and self.heartbeat_remaining is None
                and countdown.descends(
                    self.schedule_to_close_remaining,
                    before(self).schedule_to_close_remaining,
                )
            )
        if self.closed:
            return True
        return (
            countdown.descends(
                self.schedule_to_close_remaining,
                before(self).schedule_to_close_remaining,
            )
            and countdown.descends(
                self.schedule_to_start_remaining,
                before(self).schedule_to_start_remaining,
            )
            and countdown.descends(
                self.start_to_close_remaining, before(self).start_to_close_remaining
            )
            and countdown.descends(
                self.heartbeat_remaining, before(self).heartbeat_remaining
            )
        )

    @property
    def due(self) -> TimeoutType | None:
        """The expiry the next Tick selects, by the deadlines' priority."""
        return deadlines.expiring(
            schedule_to_close=countdown.tick(self.schedule_to_close_remaining),
            start_to_close=countdown.tick(self.start_to_close_remaining),
            heartbeat=countdown.tick(self.heartbeat_remaining),
            schedule_to_start=countdown.tick(self.schedule_to_start_remaining),
        )

    @property
    def follows_priority(self) -> bool:
        """A global or waiting expiry times out; an attempt's expiry retries below the cap."""
        if before(self).due is None:
            return self.phase == before(self).phase
        if (
            before(self).due == TimeoutType.SCHEDULE_TO_CLOSE
            or before(self).due == TimeoutType.SCHEDULE_TO_START
            or before(self).cancel_requested
            or before(self).attempt == World.maximum_attempts
        ):
            return self.phase == Phase.TIMED_OUT
        return self.phase == Phase.SCHEDULED

    def stale(self, attempt: int) -> bool:
        """A live activity addressed at another attempt."""
        return not self.closed and attempt != self.attempt

    def fail(self) -> None:
        self.phase = Phase.FAILED
        self.clear_terminal()

    def retry(self) -> None:
        self.attempt += 1
        self.phase = Phase.SCHEDULED
        self.start_to_close_remaining = None
        self.heartbeat_remaining = None
        self.schedule_to_start_remaining = countdown.arm(World.schedule_to_start)

    def time_out(self) -> None:
        self.phase = Phase.TIMED_OUT
        self.clear_terminal()

    def time_out_attempt(self) -> None:
        if self.cancel_requested:
            self.time_out()
        elif self.attempt < World.maximum_attempts:
            self.retry()
        else:
            self.time_out()

    def clear_terminal(self) -> None:
        self.cancel_requested = False
        self.schedule_to_start_remaining = None
        self.start_to_close_remaining = None
        self.schedule_to_close_remaining = None
        self.heartbeat_remaining = None

    def decrement(self) -> None:
        self.schedule_to_start_remaining = countdown.tick(
            self.schedule_to_start_remaining
        )
        self.start_to_close_remaining = countdown.tick(self.start_to_close_remaining)
        self.schedule_to_close_remaining = countdown.tick(
            self.schedule_to_close_remaining
        )
        self.heartbeat_remaining = countdown.tick(self.heartbeat_remaining)

    @invariant
    def policy_in_range(self):
        # Tautological, since the World declares these ranges; kept for name parity with Rust.
        assert 1 <= World.maximum_attempts <= MAX_ATTEMPTS
        assert countdown.within(World.schedule_to_start, MAX_TICKS)
        assert countdown.within(World.start_to_close, MAX_TICKS)
        assert countdown.within(World.schedule_to_close, MAX_TICKS)
        assert countdown.within(World.heartbeat_timeout, MAX_TICKS)

    @invariant
    def attempt_within_policy(self):
        assert 1 <= self.attempt <= World.maximum_attempts

    @invariant
    def countdowns_within_budget(self):
        assert countdown.within(
            self.schedule_to_start_remaining, World.schedule_to_start
        )
        assert countdown.within(self.start_to_close_remaining, World.start_to_close)
        assert countdown.within(
            self.schedule_to_close_remaining, World.schedule_to_close
        )
        assert countdown.within(self.heartbeat_remaining, World.heartbeat_timeout)

    @invariant
    def deadline_arming(self):
        assert countdown.armed(self.schedule_to_start_remaining) == (
            self.phase == Phase.SCHEDULED and World.schedule_to_start is not None
        )
        assert countdown.armed(self.start_to_close_remaining) == (
            self.phase == Phase.STARTED and World.start_to_close is not None
        )
        assert countdown.armed(self.heartbeat_remaining) == (
            self.phase == Phase.STARTED and World.heartbeat_timeout is not None
        )
        assert countdown.armed(self.schedule_to_close_remaining) == (
            not self.closed and World.schedule_to_close is not None
        )

    @invariant
    def pending_is_cooperative(self):
        assert not self.cancel_requested or self.phase == Phase.STARTED

    @invariant
    def terminal_remains(self):
        assert closable.terminal_remains(self, before(self))

    @invariant
    def closed_rejects(self):
        assert closable.closed_rejects(
            self, before(self), outcome(), Rejection.NOT_FOUND
        )

    @invariant
    def global_never_replenished(self):
        assert (
            before(self).closed
            or self.closed
            or World.schedule_to_close is None
            or countdown.never_replenished(
                self.schedule_to_close_remaining,
                before(self).schedule_to_close_remaining,
            )
        )

    @invariant
    def attempt_changes_only_on_retry(self):
        assert self.attempt <= World.maximum_attempts
        assert self.attempt == before(self).attempt or (
            before(self).phase == Phase.STARTED
            and self.phase == Phase.SCHEDULED
            and not before(self).cancel_requested
            and self.attempt == before(self).attempt + 1
        )
        assert (
            before(self).phase != Phase.STARTED
            or self.phase != Phase.SCHEDULED
            or (
                not before(self).cancel_requested
                and self.attempt == before(self).attempt + 1
            )
        )

    fair_worker: Scope = fair(poll, respond_completed)
    answered: Scope = only(respond_failed) | fair(respond_failed)

    @progress(assuming=fair_worker)
    def eventually_closed(self):
        if not self.closed:
            eventually(self.closed)

    @progress(assuming=answered)
    def running_failure_is_accepted(self):
        if self.phase == Phase.STARTED:
            eventually(self.phase != Phase.STARTED)
