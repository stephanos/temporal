"""One Workflow Update in one Update Registry lifetime, with buffered commit and rollback.

Authored from `service/history/workflow/update` at Temporal 836249e751; the line numbers are
`update.go`'s unless a file is named. The Update starts absent; `admit` creates it. `clear` ends
the lifetime, after which only `rollback` is enabled. The observation map is in README.md.
"""

from enum import Enum, auto

from umpire import (
    Client,
    Fact,
    Model,
    Record,
    Rejection,
    System,
    action,
    before,
    between,
    emit,
    invariant,
    list_of,
)

# The buffer reaches two callbacks; an append past the bound is a step failure. Four slots
# unroll `commit` into 4,096 branches, more than TLC's default heap parses.
MAX_EFFECTS = 3


class State(Enum):
    """The server `state` (state.go:13)."""

    CREATED = auto()
    PROVISIONALLY_ADMITTED = auto()
    ADMITTED = auto()
    SENT = auto()
    PROVISIONALLY_ACCEPTED = auto()
    ACCEPTED = auto()
    PROVISIONALLY_COMPLETED = auto()
    PROVISIONALLY_COMPLETED_AFTER_ACCEPTED = auto()
    COMPLETED = auto()
    PROVISIONALLY_ABORTED = auto()
    ABORTED = auto()


class AbortReason(Enum):
    REGISTRY_CLEARED = auto()
    WORKFLOW_COMPLETED = auto()
    WORKFLOW_CONTINUING = auto()
    WORKFLOW_TASK_FAILED = auto()


class OutcomeKind(Enum):
    SUCCESS = auto()
    FAILURE = auto()
    REJECTION = auto()
    ABORT_FAILURE = auto()  # AcceptedUpdateCompletedWorkflowFailure


class ErrorKind(Enum):
    ABORTED_BY_SERVER = (
        auto()
    )  # registryClearedErr, returned as AbortedByServerErr (:239)
    WORKFLOW_CLOSING = auto()  # AbortedByWorkflowClosingErr
    WORKFLOW_CONTINUING = auto()  # consts.ErrWorkflowClosing
    TASK_FAILED = auto()  # workflowTaskFailErr


class Call(Enum):
    """The call that registered a buffered callback pair."""

    ACCEPT = auto()
    REJECT = auto()
    RESPOND = auto()
    ABORT = auto()


class StageAdmitted(Record): ...


class StageAccepted(Record): ...


class StageCompleted(Record):
    outcome: OutcomeKind


class WaitFailed(Record):
    error: ErrorKind


# What `WaitLifecycleStage(ctx, UNSPECIFIED, 0)` returns on the original handle (:163).
type Status = StageAdmitted | StageAccepted | StageCompleted | WaitFailed


class Effect(Record):
    """A callback pair in the `effect.Buffer`: the state its rollback restores, and what its
    commit reports to the client."""

    call: Call
    prev: State
    sets: Status


class Settled(Fact):
    call: Call


class RolledBack(Fact):
    call: Call


class AdmitFailed(Fact):
    error: ErrorKind


class Caller(Client): ...


class Worker(Client): ...


class History(System): ...


FINAL = frozenset({State.COMPLETED, State.ABORTED})
UNABORTABLE = frozenset({State.COMPLETED, State.PROVISIONALLY_ABORTED, State.ABORTED})
PRE_ACCEPTED = frozenset(
    {State.CREATED, State.PROVISIONALLY_ADMITTED, State.ADMITTED, State.SENT}
)
ACCEPTABLE = frozenset({State.ADMITTED, State.SENT})  # checkStateSet, :623 and :723
RESPONDABLE = frozenset({State.PROVISIONALLY_ACCEPTED, State.ACCEPTED})  # :787
PAST_ACCEPTANCE = frozenset(
    {State.PROVISIONALLY_ACCEPTED, State.ACCEPTED, State.PROVISIONALLY_COMPLETED}
)
CLEARED = WaitFailed(error=ErrorKind.ABORTED_BY_SERVER)
UNUSED = Effect(call=Call.ACCEPT, prev=State.CREATED, sets=StageAdmitted())


class Update(Model):
    phase: State = State.CREATED
    resident: bool = False  # in the registry's map
    client: Status = StageAdmitted()
    accepted_events: int = between(0, 2, starts=0)  # durable UpdateAccepted events
    effects: list[Effect] = list_of(max_length=MAX_EFFECTS)
    can_add_event: bool = True
    cleared: bool = False

    @action(Caller)
    def admit(self):
        """`FindOrCreate` (registry.go:244) and `Admit` (:321), over `effect.Immediate`
        (updateworkflow/api.go:167). Admitting an existing Update changes nothing (:325)."""
        assert not self.cleared  # noqa: UMP313
        assert self.resident or self.phase == State.CREATED  # noqa: UMP313
        self.resident = True
        if self.phase == State.CREATED and not self.can_add_event:
            self.abort_update(AbortReason.WORKFLOW_COMPLETED, buffered=False)  # :339
            emit(AdmitFailed(error=ErrorKind.WORKFLOW_CLOSING))  # :342
        elif self.phase == State.CREATED:
            self.phase = State.ADMITTED  # through ProvisionallyAdmitted, :354 and :359

    @action(History)
    def send(self):
        """`Registry.Send` (registry.go:349) moves an admitted Update to Sent (:582)."""
        assert not self.cleared
        assert self.resident
        assert self.phase == State.ADMITTED
        self.phase = State.SENT

    @action(Worker)
    def accept(self):
        """An Acceptance through `OnProtocolMessage` (:516, `onAcceptanceMsg` :613)."""
        assert not self.cleared  # noqa: UMP313
        assert self.resident  # noqa: UMP313
        if self.can_add_event and self.phase not in ACCEPTABLE:
            raise Rejection.INVALID_ARGUMENT
        if not self.can_add_event:
            self.abort_update(AbortReason.WORKFLOW_COMPLETED, buffered=True)  # :537
        else:
            self.buffer(Call.ACCEPT, State.PROVISIONALLY_ACCEPTED, StageAccepted())

    @action(Worker)
    def reject(self):
        """A Rejection (:718). It writes no event, so a closed store takes it too (:536)."""
        assert not self.cleared  # noqa: UMP313
        assert self.resident  # noqa: UMP313
        if self.phase not in ACCEPTABLE:
            raise Rejection.INVALID_ARGUMENT
        self.buffer(
            Call.REJECT,
            State.PROVISIONALLY_COMPLETED,
            StageCompleted(outcome=OutcomeKind.REJECTION),
        )

    @action(Worker)
    def respond(self, success: bool):
        """A Response with a success or a failure outcome (`onResponseMsg` :783)."""
        assert not self.cleared  # noqa: UMP313
        assert self.resident  # noqa: UMP313
        if self.can_add_event and self.phase not in RESPONDABLE:
            raise Rejection.INVALID_ARGUMENT
        if not self.can_add_event:
            self.abort_update(AbortReason.WORKFLOW_COMPLETED, buffered=True)  # :537
        elif success:
            self.buffer(
                Call.RESPOND,
                State.PROVISIONALLY_COMPLETED,
                StageCompleted(outcome=OutcomeKind.SUCCESS),
            )
        else:
            self.buffer(
                Call.RESPOND,
                State.PROVISIONALLY_COMPLETED,
                StageCompleted(outcome=OutcomeKind.FAILURE),
            )

    @action(History)
    def abort(self, reason: AbortReason):
        """`Registry.Abort` (registry.go:301) over `effect.Immediate`. Its callers run it with
        no buffered effects (respondworkflowtaskcompleted/api.go:506-510, :739)."""
        assert not self.cleared
        assert self.resident
        assert len(self.effects) == 0
        assert reason != AbortReason.REGISTRY_CLEARED
        self.abort_update(reason, buffered=False)
        assert not (
            before(self).phase in PAST_ACCEPTANCE
            and reason != AbortReason.WORKFLOW_TASK_FAILED
        ) or self.client == StageCompleted(outcome=OutcomeKind.ABORT_FAILURE), (
            "an accepted update fails when the workflow closes"
        )  # abort_reason.go:62, :78
        assert not (
            before(self).phase in PAST_ACCEPTANCE
            and reason == AbortReason.WORKFLOW_TASK_FAILED
        ) or self == before(self), (
            "a task failure spares an accepted update"
        )  # abort_reason.go:97-100

    @action(History)
    def abort_accepted(self):
        """`AbortAccepted(WorkflowCompleted, effects)` (registry.go:311), which
        RespondWorkflowTaskCompleted calls once the workflow has closed (api.go:487-488)."""
        assert not self.cleared
        assert self.resident
        assert not self.can_add_event
        assert self.phase in RESPONDABLE  # registry.go:313
        self.abort_update(AbortReason.WORKFLOW_COMPLETED, buffered=True)

    @action(History)
    def clear(self):
        """`ContextImpl.Clear` (context.go:174) after a persistence error (context.go:900):
        `Registry.Clear` (registry.go:382) aborts at once with RegistryCleared and drops the map."""
        assert not self.cleared
        if self.resident:
            self.abort_update(AbortReason.REGISTRY_CLEARED, buffered=False)
        self.resident = False
        self.cleared = True
        assert not (
            before(self).resident and before(self).phase not in UNABORTABLE
        ) or (
            self.phase == State.ABORTED and not isinstance(self.client, StageCompleted)
        ), "a cleared update gets an error"  # abort_reason.go:38-45
        assert (
            before(self).phase not in UNABORTABLE or self.phase == before(self).phase
        ), (
            "clear skips a settled or provisionally aborted update"
        )  # abort_reason.go:47-49

    @action(History)
    def commit(self):
        """`effect.Buffer.Apply` (buffer.go:32) once the transaction persists (api.go:747)."""
        assert not self.cleared
        assert len(self.effects) > 0
        self.accepted_events += (
            1 if any(e.call == Call.ACCEPT for e in self.effects) else 0
        )
        for i in range(MAX_EFFECTS):
            at = i
            if at < len(self.effects):
                self.settle(self.effects[at] if 0 <= at < len(self.effects) else UNUSED)
        self.effects = []

    @action(History)
    def rollback(self):
        """`effect.Buffer.Cancel` (buffer.go:46) after a persistence error (api.go:703)."""
        assert len(self.effects) > 0
        for i in range(MAX_EFFECTS):
            at = len(self.effects) - 1 - i
            if at >= 0:
                self.restore(
                    self.effects[at] if 0 <= at < len(self.effects) else UNUSED
                )
        self.effects = []

    @action(History)
    def close_workflow(self):
        """The workflow closes, so `CanAddEvent` (workflow/util.go:243) is false for good."""
        assert not self.cleared
        assert self.can_add_event
        self.can_add_event = False

    def buffer(self, call: Call, provisional: State, sets: Status):
        self.effects = self.effects + [Effect(call=call, prev=self.phase, sets=sets)]
        self.phase = provisional

    def abort_update(self, reason: AbortReason, buffered: bool):
        """`abort` (:259): its commit callback runs now over `effect.Immediate`, else later."""
        result = self.abort_result(reason)
        if result is not None:
            prev = self.phase
            self.phase = State.PROVISIONALLY_ABORTED
            if buffered:
                self.effects = self.effects + [
                    Effect(call=Call.ABORT, prev=prev, sets=result)
                ]
            else:
                self.settle_abort(result)

    def abort_result(self, reason: AbortReason) -> Status | None:
        """`reasonStateMatrix` (abort_reason.go:35); `None` where abort does nothing."""
        if self.phase in UNABORTABLE:
            return None
        if reason == AbortReason.REGISTRY_CLEARED:
            return CLEARED
        if reason == AbortReason.WORKFLOW_TASK_FAILED:
            if self.phase == State.SENT:
                return WaitFailed(error=ErrorKind.TASK_FAILED)
            if self.phase in PRE_ACCEPTED:
                return CLEARED
            return None
        if self.phase not in PRE_ACCEPTED:
            return StageCompleted(outcome=OutcomeKind.ABORT_FAILURE)
        if reason == AbortReason.WORKFLOW_CONTINUING:
            return WaitFailed(error=ErrorKind.WORKFLOW_CONTINUING)
        return WaitFailed(error=ErrorKind.WORKFLOW_CLOSING)

    def settle(self, e: Effect):
        """The commit callback of `e`, under its Go guard."""
        emit(Settled(call=e.call))
        match e.call:
            case Call.ACCEPT:  # :666
                if (
                    self.phase == State.PROVISIONALLY_COMPLETED
                    or self.phase == State.PROVISIONALLY_ABORTED
                ):
                    self.phase = (
                        State.PROVISIONALLY_COMPLETED_AFTER_ACCEPTED
                    )  # :682, :696
                elif self.phase == State.PROVISIONALLY_ACCEPTED:
                    self.phase = State.ACCEPTED
                    self.client = e.sets
            case Call.REJECT | Call.RESPOND:  # :755, :798
                if self.phase == State.PROVISIONALLY_COMPLETED or (
                    e.call == Call.RESPOND
                    and self.phase == State.PROVISIONALLY_COMPLETED_AFTER_ACCEPTED
                ):
                    self.complete(e.sets)
            case Call.ABORT:  # :277
                self.settle_abort(e.sets)

    def settle_abort(self, result: Status):
        if (
            self.phase == State.PROVISIONALLY_ABORTED
            or self.phase == State.PROVISIONALLY_COMPLETED_AFTER_ACCEPTED
        ):
            # An accepted Update whose outcome future holds registryClearedErr still
            # reports ACCEPTED (:198-219); after acceptance in this commit, :297 sets it so.
            accepted = (
                self.client == StageAccepted()
                or self.phase == State.PROVISIONALLY_COMPLETED_AFTER_ACCEPTED
            )
            self.phase = State.ABORTED
            self.client = self.client if accepted and result == CLEARED else result

    def complete(self, result: Status):
        """A completion; `onComplete` removes the Update from the registry (registry.go:394)."""
        self.phase = State.COMPLETED
        self.client = result
        self.resident = False

    def restore(self, e: Effect):
        """The rollback callback of `e`, under its Go guard."""
        emit(RolledBack(call=e.call))
        guard = State.PROVISIONALLY_ACCEPTED  # :704
        if e.call == Call.REJECT or e.call == Call.RESPOND:
            guard = State.PROVISIONALLY_COMPLETED  # :771, :824
        elif e.call == Call.ABORT:
            guard = State.PROVISIONALLY_ABORTED  # :309
        if self.phase == guard:
            self.phase = e.prev

    @invariant
    def transient_states_stay_inside_a_call(self):
        # Admission settles inside `Admit`, and :682/:696 assign without `setState`.
        assert self.phase != State.PROVISIONALLY_ADMITTED
        assert self.phase != State.PROVISIONALLY_COMPLETED_AFTER_ACCEPTED

    @invariant
    def settled_is_final(self):
        # :257 and the guards of every callback (:278, :309, :667, :704, :756, :799).
        assert before(self).phase not in FINAL or self.phase == before(self).phase

    @invariant
    def acceptance_is_written_once(self):
        # `checkStateSet` admits an Acceptance only before acceptance (:623).
        assert self.accepted_events <= 1
        assert self.accepted_events >= before(self).accepted_events

    @invariant
    def acceptance_outlives_early_errors(self):
        # abort_reason.go:56-62: a client that saw acceptance gets a result, not an error.
        assert (
            self.accepted_events == 0
            or not isinstance(self.client, StageAdmitted)
            and not isinstance(self.client, WaitFailed)
        )
