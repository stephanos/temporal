# The Update API as a client would expect it, stated as claims the server's current behaviour
# refutes on purpose (fn-332.3): `umpire check explore native --record-out` writes each refutation
# as a judged record that conformance/update replays against the unmodified package. The first
# two claims are one server defect, the second for an Update that was sent to the worker. The
# other two are observations the owner has not called defects: a rejection reads as COMPLETED
# because the API enum has no REJECTED stage, and an aborted Update stays in the registry because
# registry.go:86-87 excludes only completed and rejected ones.
from umpire import invariant, known, path

from update import FINAL, OutcomeKind, Phase, StageCompleted
from update import Update as Healthy


class Update(Healthy):
    @invariant
    def no_delivered_waiter_left_behind(self):
        # The same claim for an Update that was sent to the worker, which is how production
        # reaches it: the worker closes the workflow and sends a trailing Acceptance, and a
        # persistence error then clears the registry before the rollback.
        assert not (
            self.cleared and len(self.effects) == 0 and self.phase == Phase.SENT
        )

    @invariant
    def no_waiter_left_behind(self):
        # Once the registry is cleared and no callback is pending, a live Update has been
        # settled, or no handle still waits on a future that nothing sets.
        assert not (
            self.cleared
            and len(self.effects) == 0
            and self.phase != Phase.CREATED
            and self.phase not in FINAL
        )

    @invariant
    def aborted_leaves_registry(self):
        assert self.phase != Phase.ABORTED or not self.resident

    @invariant
    def rejection_reported_distinctly(self):
        assert self.client != StageCompleted(outcome=OutcomeKind.REJECTION)


known(
    Update.no_delivered_waiter_left_behind,
    path[
        ...,
        Update.close_workflow,
        ...,
        Update.where(phase=Phase.PROVISIONALLY_ABORTED),
        Update.clear,
        Update.rollback,
    ],
    reason="Clear drops the provisionally aborted Update, then rollback leaves the sent Update waiting.",
    ticket="TBD",
)


known(
    Update.no_waiter_left_behind,
    path[
        ...,
        Update.close_workflow,
        ...,
        Update.where(phase=Phase.PROVISIONALLY_ABORTED),
        Update.clear,
        Update.rollback,
    ],
    reason="Rollback after Clear leaves a live Update without a registry or a settled future.",
    ticket="TBD",
)


# Both an explicit abort and an immediate abort during admission after close leave the
# Update resident. This pattern uses the admission common to both routes, so a later
# refutation after the same admission also matches.
known(
    Update.aborted_leaves_registry,
    path[..., Update.where(resident=False), Update.admit, ...],
    reason="The registry keeps an aborted Update after admission because it removes only completed and rejected Updates.",
    ticket="TBD",
)


known(
    Update.rejection_reported_distinctly,
    path[..., Update.reject, ..., Update.commit],
    reason="The API lifecycle enum has no REJECTED stage, so a committed rejection reads as COMPLETED.",
    ticket="TBD",
)
