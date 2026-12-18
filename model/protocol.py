"""The standalone activity protocol, authored from the pinned API rather than the feature Model.

It keeps what the feature Model forgets: a terminal outcome apart from the lifecycle, the last
failure's cause, which survives a later success, and every latent budget. Terminal steps clear
every budget and the pending cancellation bit.
"""

from enum import Enum, auto

from umpire import (
    ACCEPTED,
    Client,
    Model,
    Rejection,
    Scope,
    System,
    abstraction,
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

from activity import Activity, Phase
from stdlib import countdown, deadlines
from stdlib.deadlines import Expired, TimeoutType

MAX_ATTEMPTS = 3
MAX_TICKS = 3


class Lifecycle(Enum):
    QUEUED = auto()
    EXECUTING = auto()
    CLOSED = auto()


class Terminal(Enum):
    NONE = auto()
    COMPLETED = auto()
    FAILED = auto()
    CANCELED = auto()
    TIMED_OUT = auto()


class Failure(Enum):
    """The last failed attempt's cause, kept apart from the terminal outcome."""

    NONE = auto()
    RETRYABLE_WORKER = auto()
    PERMANENT_WORKER = auto()
    SCHEDULE_TO_START = auto()
    START_TO_CLOSE = auto()
    SCHEDULE_TO_CLOSE = auto()
    HEARTBEAT = auto()


def cause(expiry: TimeoutType) -> Failure:
    """The failure an expiry retains."""
    if expiry == TimeoutType.SCHEDULE_TO_CLOSE:
        return Failure.SCHEDULE_TO_CLOSE
    if expiry == TimeoutType.START_TO_CLOSE:
        return Failure.START_TO_CLOSE
    if expiry == TimeoutType.HEARTBEAT:
        return Failure.HEARTBEAT
    return Failure.SCHEDULE_TO_START


class World:
    """Exact effective parameters; `None` is an absent timeout and zero is not admitted."""

    maximum_attempts: int = between(1, MAX_ATTEMPTS)
    schedule_to_start: int | None = between(1, MAX_TICKS)
    start_to_close: int | None = between(1, MAX_TICKS)
    schedule_to_close: int | None = between(1, MAX_TICKS)
    heartbeat_timeout: int | None = between(1, MAX_TICKS)


class Caller(Client): ...


class Matching(System): ...


class Worker(Client): ...


class Deadline(System): ...


class Protocol(Model, world=World, refines=Activity):
    lifecycle: Lifecycle = Lifecycle.QUEUED
    attempt: int = between(1, MAX_ATTEMPTS, starts=1)
    cancellation_pending: bool = False
    terminal_outcome: Terminal = Terminal.NONE
    retained_failure: Failure = Failure.NONE
    # Current queue visit.
    queued_budget: int | None = between(0, MAX_TICKS, starts=World.schedule_to_start)
    # Current attempt.
    attempt_budget: int | None = between(0, MAX_TICKS, starts=None)
    # Spanning every queue visit and attempt.
    execution_budget: int | None = between(0, MAX_TICKS, starts=World.schedule_to_close)
    # Current heartbeat interval.
    heartbeat_budget: int | None = between(0, MAX_TICKS, starts=None)

    @action(Caller)
    def request_cancel(self):
        """A fresh cancellation intent; request-ID replay is outside the selected actions."""
        if self.closed:
            raise Rejection.NOT_FOUND
        if self.cancellation_pending:
            raise Rejection.FAILED_PRECONDITION

        if self.lifecycle == Lifecycle.EXECUTING:
            self.cancellation_pending = True
        else:
            self.close(Terminal.CANCELED)
        assert not self.cancellation_pending or self.running_state_kept, (
            "cancellation request preserves running timers"
        )

    @action(Matching)
    def poll(self, attempt: int = between(1, World.maximum_attempts)):
        """Assign the queued attempt to a worker."""
        assert self.lifecycle == Lifecycle.QUEUED or self.stale(attempt)
        if attempt != self.attempt:
            raise Rejection.FAILED_PRECONDITION

        self.lifecycle = Lifecycle.EXECUTING
        self.queued_budget = None
        self.attempt_budget = countdown.arm(World.start_to_close)
        self.heartbeat_budget = countdown.arm(World.heartbeat_timeout)

    @action(Worker)
    def respond_completed(self, attempt: int = between(1, World.maximum_attempts)):
        """Complete the running attempt; a late answer from another attempt is not found."""
        assert self.lifecycle == Lifecycle.EXECUTING or self.stale(attempt)  # noqa: UMP313
        if attempt != self.attempt:
            raise Rejection.NOT_FOUND

        self.close(Terminal.COMPLETED)

    @action(Worker)
    def respond_failed(
        self, retryable: bool, attempt: int = between(1, World.maximum_attempts)
    ):
        """Fail the running attempt; retry only below the cap with no pending request."""
        assert self.lifecycle == Lifecycle.EXECUTING or self.stale(attempt)  # noqa: UMP313
        if attempt != self.attempt:
            raise Rejection.NOT_FOUND

        if retryable:
            self.retained_failure = Failure.RETRYABLE_WORKER
        else:
            self.retained_failure = Failure.PERMANENT_WORKER
        if (
            retryable
            and not self.cancellation_pending
            and self.attempt < World.maximum_attempts
        ):
            self.retry()
        else:
            self.close(Terminal.FAILED)

    @action(Worker)
    def record_heartbeat(self, attempt: int = between(1, World.maximum_attempts)):
        """Reset the heartbeat interval; the response reports the existing pending bit.

        A heartbeat from another attempt is not found.
        """
        assert self.lifecycle == Lifecycle.EXECUTING or self.stale(attempt)  # noqa: UMP313
        if attempt != self.attempt:
            raise Rejection.NOT_FOUND

        self.heartbeat_budget = countdown.arm(World.heartbeat_timeout)
        assert self.only_heartbeat_reset, "heartbeat resets only its interval"

    @action(Worker)
    def respond_canceled(self, attempt: int = between(1, World.maximum_attempts)):
        """Acknowledge the pending cancellation of this attempt."""
        assert self.pending_cancel or self.stale(attempt)  # noqa: UMP313
        if attempt != self.attempt:
            raise Rejection.NOT_FOUND

        self.close(Terminal.CANCELED)

    @action(Deadline)
    def tick(self):
        """Consume every armed budget once, then select one expiry by priority."""
        assert not self.closed
        assert self.armed
        self.consume()
        expiry = deadlines.expiring(
            schedule_to_close=self.execution_budget,
            start_to_close=self.attempt_budget,
            heartbeat=self.heartbeat_budget,
            schedule_to_start=self.queued_budget,
        )
        if expiry == TimeoutType.SCHEDULE_TO_CLOSE:
            self.close(Terminal.TIMED_OUT)
        elif expiry == TimeoutType.START_TO_CLOSE or expiry == TimeoutType.HEARTBEAT:
            self.attempt_expired()
        elif expiry == TimeoutType.SCHEDULE_TO_START:
            self.close(Terminal.TIMED_OUT)
        if expiry is not None:
            self.retained_failure = cause(expiry)
            emit(Expired(timeout=expiry))
        assert self.closed or countdown.descends(
            self.execution_budget, before(self).execution_budget
        ), "every live budget descends"
        assert (
            self.closed or self.attempt != before(self).attempt or self.local_descended
        ), "every live budget descends"
        assert before(self).execution_budget != 1 or (
            self.terminal_outcome == Terminal.TIMED_OUT
            and self.retained_failure == Failure.SCHEDULE_TO_CLOSE
        ), "execution expiry dominates"
        assert (
            before(self).due is None
            or before(self).due == TimeoutType.SCHEDULE_TO_CLOSE
            or self.retained_failure == before(self).due_cause
        ), "local expiry priority retains its cause"
        assert (
            not before(self).cancellation_pending
            or not self.closed
            or self.terminal_outcome == Terminal.TIMED_OUT
        ), "pending expiry is not acknowledgement"

    @property
    def closed(self) -> bool:
        return self.lifecycle == Lifecycle.CLOSED

    @property
    def armed(self) -> bool:
        return (
            countdown.armed(self.queued_budget)
            or countdown.armed(self.attempt_budget)
            or countdown.armed(self.execution_budget)
            or countdown.armed(self.heartbeat_budget)
        )

    @property
    def pending_cancel(self) -> bool:
        return self.lifecycle == Lifecycle.EXECUTING and self.cancellation_pending

    @property
    def running_state_kept(self) -> bool:
        """No budget, attempt or retained failure changed in this step."""
        return (
            self.queued_budget == before(self).queued_budget
            and self.attempt_budget == before(self).attempt_budget
            and self.execution_budget == before(self).execution_budget
            and self.heartbeat_budget == before(self).heartbeat_budget
            and self.attempt == before(self).attempt
            and self.retained_failure == before(self).retained_failure
        )

    @property
    def only_heartbeat_reset(self) -> bool:
        """Still executing, with only the heartbeat interval rearmed."""
        return (
            self.lifecycle == Lifecycle.EXECUTING
            and self.attempt == before(self).attempt
            and self.cancellation_pending == before(self).cancellation_pending
            and self.terminal_outcome == before(self).terminal_outcome
            and self.retained_failure == before(self).retained_failure
            and self.queued_budget == before(self).queued_budget
            and self.attempt_budget == before(self).attempt_budget
            and self.execution_budget == before(self).execution_budget
            and self.heartbeat_budget == countdown.arm(World.heartbeat_timeout)
        )

    @property
    def local_descended(self) -> bool:
        """The queue, attempt and heartbeat budgets each lost one tick."""
        return (
            countdown.descends(self.queued_budget, before(self).queued_budget)
            and countdown.descends(self.attempt_budget, before(self).attempt_budget)
            and countdown.descends(self.heartbeat_budget, before(self).heartbeat_budget)
        )

    @property
    def due(self) -> TimeoutType | None:
        """The expiry the next Tick selects: the budgets at one, by the deadlines' priority."""
        return deadlines.expiring(
            schedule_to_close=countdown.tick(self.execution_budget),
            start_to_close=countdown.tick(self.attempt_budget),
            heartbeat=countdown.tick(self.heartbeat_budget),
            schedule_to_start=countdown.tick(self.queued_budget),
        )

    @property
    def rearmed_for_retry(self) -> bool:
        """A fresh queue visit with no attempt timers, outcome or pending request."""
        return (
            self.queued_budget == countdown.arm(World.schedule_to_start)
            and self.attempt_budget is None
            and self.heartbeat_budget is None
            and self.terminal_outcome == Terminal.NONE
            and not self.cancellation_pending
        )

    @property
    def phase(self) -> Phase:
        """The feature Model's phase: an open lifecycle by name, a closed one by its outcome."""
        if self.lifecycle == Lifecycle.QUEUED:
            return Phase.SCHEDULED
        if self.lifecycle == Lifecycle.EXECUTING:
            return Phase.STARTED
        if self.terminal_outcome == Terminal.COMPLETED:
            return Phase.COMPLETED
        if self.terminal_outcome == Terminal.FAILED:
            return Phase.FAILED
        if self.terminal_outcome == Terminal.CANCELED:
            return Phase.CANCELED
        return Phase.TIMED_OUT

    @property
    def due_cause(self) -> Failure:
        """The failure the next Tick's expiry retains, `NONE` when none is due."""
        expiry = self.due
        if expiry is None:
            return Failure.NONE
        return cause(expiry)

    def stale(self, attempt: int) -> bool:
        """An open execution addressed at another attempt."""
        return not self.closed and attempt != self.attempt

    def attempt_expired(self) -> None:
        if not self.cancellation_pending and self.attempt < World.maximum_attempts:
            self.retry()
        else:
            self.close(Terminal.TIMED_OUT)

    def retry(self) -> None:
        self.attempt += 1
        self.lifecycle = Lifecycle.QUEUED
        self.queued_budget = countdown.arm(World.schedule_to_start)
        self.attempt_budget = None
        self.heartbeat_budget = None

    def close(self, result: Terminal) -> None:
        self.terminal_outcome = result
        self.lifecycle = Lifecycle.CLOSED
        self.cancellation_pending = False
        self.queued_budget = None
        self.attempt_budget = None
        self.execution_budget = None
        self.heartbeat_budget = None

    def consume(self) -> None:
        self.queued_budget = countdown.tick(self.queued_budget)
        self.attempt_budget = countdown.tick(self.attempt_budget)
        self.execution_budget = countdown.tick(self.execution_budget)
        self.heartbeat_budget = countdown.tick(self.heartbeat_budget)

    @abstraction
    def activity(self) -> Activity:
        """The feature Model's state: its phase, and every budget under its own name."""
        return Activity(
            phase=self.phase,
            attempt=self.attempt,
            cancel_requested=self.cancellation_pending,
            schedule_to_start_remaining=self.queued_budget,
            start_to_close_remaining=self.attempt_budget,
            schedule_to_close_remaining=self.execution_budget,
            heartbeat_remaining=self.heartbeat_budget,
        )

    @invariant
    def selected_attempts(self):
        assert 1 <= World.maximum_attempts <= MAX_ATTEMPTS
        assert 1 <= self.attempt <= World.maximum_attempts

    @invariant
    def outcome_and_pending_are_distinct(self):
        assert self.closed == (self.terminal_outcome != Terminal.NONE)
        assert not self.cancellation_pending or self.lifecycle == Lifecycle.EXECUTING

    @invariant
    def exact_budget_arming(self):
        assert countdown.armed(self.queued_budget) == (
            self.lifecycle == Lifecycle.QUEUED and World.schedule_to_start is not None
        )
        assert countdown.armed(self.attempt_budget) == (
            self.lifecycle == Lifecycle.EXECUTING and World.start_to_close is not None
        )
        assert countdown.armed(self.execution_budget) == (
            not self.closed and World.schedule_to_close is not None
        )
        assert countdown.armed(self.heartbeat_budget) == (
            self.lifecycle == Lifecycle.EXECUTING
            and World.heartbeat_timeout is not None
        )

    @invariant
    def positive_bounded_budgets(self):
        assert countdown.within(self.queued_budget, World.schedule_to_start)
        assert countdown.within(self.attempt_budget, World.start_to_close)
        assert countdown.within(self.execution_budget, World.schedule_to_close)
        assert countdown.within(self.heartbeat_budget, World.heartbeat_timeout)

    @invariant
    def terminal_is_final(self):
        assert not before(self).closed or self == before(self)

    @invariant
    def rejection_preserves_full_state(self):
        assert outcome() == ACCEPTED or self == before(self)

    @invariant
    def attempt_changes_only_by_retry(self):
        assert self.attempt == before(self).attempt or (
            self.attempt == before(self).attempt + 1
            and before(self).lifecycle == Lifecycle.EXECUTING
            and self.lifecycle == Lifecycle.QUEUED
            and not before(self).cancellation_pending
        )

    @invariant
    def retry_rearms_queue_preserves_execution(self):
        assert self.attempt == before(self).attempt or self.rearmed_for_retry

    @invariant
    def spanning_budget_never_increases(self):
        assert (
            self.closed
            or before(self).execution_budget is None
            or countdown.never_replenished(
                self.execution_budget, before(self).execution_budget
            )
        )

    @invariant
    def pending_failure_is_not_acknowledgement(self):
        assert (
            not before(self).cancellation_pending
            or self.retained_failure == before(self).retained_failure
            or self.terminal_outcome == Terminal.FAILED
            or self.terminal_outcome == Terminal.TIMED_OUT
        )

    answered: Scope = only(respond_failed) | fair(respond_failed)

    @progress(assuming=answered)
    def running_failure_is_accepted(self):
        if self.lifecycle == Lifecycle.EXECUTING:
            eventually(self.lifecycle != Lifecycle.EXECUTING)
