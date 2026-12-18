# The Update API as a client would expect it, stated as claims the server's current behaviour
# refutes on purpose (fn-332.3): `umpire check explore native --record-out` writes each refutation
# as a judged record that conformance/update replays against the unmodified package. The first
# two claims are one server defect, the second for an Update that was sent to the worker. The
# other two are observations the owner has not called defects: a rejection reads as COMPLETED
# because the API enum has no REJECTED stage, and an aborted Update stays in the registry because
# registry.go:86-87 excludes only completed and rejected ones.
from umpire import invariant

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
