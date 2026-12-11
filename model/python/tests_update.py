"""The Update's named server paths, each one `.3` drives against `service/history/workflow/update`.

Every scenario starts with no Update and an open store. Admission settles at once, since the
Update API admits over `effect.Immediate` (updateworkflow/api.go:167), so no provisional
admission is left to roll back.
"""

from umpire import Rejection, emits, rejects, scenario

from update import (
    AdmitFailed,
    Call,
    ErrorKind,
    OutcomeKind,
    RolledBack,
    Settled,
    StageAccepted,
    StageAdmitted,
    StageCompleted,
    State,
    Update,
    WaitFailed,
)


@scenario(start=Update(accepted_events=0))
def accept_and_respond_commit_in_registration_order(u: Update):
    u.admit()
    u.send()
    u.accept()
    u.respond(success=True)
    assert u.phase == State.PROVISIONALLY_COMPLETED
    assert u.client == StageAdmitted()
    assert emits(u.commit, Settled(call=Call.ACCEPT), Settled(call=Call.RESPOND))
    assert u == Update(
        phase=State.COMPLETED,
        resident=False,
        client=StageCompleted(outcome=OutcomeKind.SUCCESS),
        accepted_events=1,
        effects=[],
    )


@scenario(start=Update(accepted_events=0))
def accept_then_abort_accepted_commit_a_failure(u: Update):
    u.admit()
    u.send()
    u.accept()
    u.close_workflow()
    u.abort_accepted()
    assert emits(u.commit, Settled(call=Call.ACCEPT), Settled(call=Call.ABORT))
    assert u == Update(
        phase=State.ABORTED,
        resident=True,
        client=StageCompleted(outcome=OutcomeKind.ABORT_FAILURE),
        accepted_events=1,
        effects=[],
        can_add_event=False,
    )


@scenario(start=Update(accepted_events=0))
def a_rolled_back_acceptance_from_admitted_restores_admitted(u: Update):
    u.admit()
    u.accept()
    assert emits(u.rollback, RolledBack(call=Call.ACCEPT))
    assert u == Update(
        phase=State.ADMITTED, resident=True, accepted_events=0, effects=[]
    )


@scenario(start=Update(accepted_events=0))
def a_rolled_back_acceptance_from_sent_restores_sent(u: Update):
    u.admit()
    u.send()
    u.accept()
    assert emits(u.rollback, RolledBack(call=Call.ACCEPT))
    assert u == Update(phase=State.SENT, resident=True, accepted_events=0, effects=[])


@scenario(start=Update(accepted_events=0))
def clearing_a_sent_update_aborts_it_by_server(u: Update):
    u.admit()
    u.send()
    u.clear()
    assert u == Update(
        phase=State.ABORTED,
        resident=False,
        client=WaitFailed(error=ErrorKind.ABORTED_BY_SERVER),
        accepted_events=0,
        cleared=True,
    )
    assert rejects(u.rollback)  # nothing buffered
    assert rejects(u.admit)  # the lifetime is over


@scenario(start=Update(accepted_events=0))
def clearing_an_accepted_update_still_reports_accepted(u: Update):
    u.admit()
    u.send()
    u.accept()
    u.commit()
    assert u.client == StageAccepted()
    u.clear()
    assert u == Update(
        phase=State.ABORTED,
        resident=False,
        client=StageAccepted(),
        accepted_events=1,
        cleared=True,
    )


@scenario(start=Update(accepted_events=0))
def a_persistence_error_leaves_the_aborted_acceptance_detached_in_sent(u: Update):
    u.admit()
    u.send()
    u.accept()
    u.close_workflow()
    u.abort_accepted()
    assert u.phase == State.PROVISIONALLY_ABORTED
    u.clear()
    assert u.phase == State.PROVISIONALLY_ABORTED  # skipped by RegistryCleared
    assert rejects(u.commit)
    assert emits(u.rollback, RolledBack(call=Call.ABORT), RolledBack(call=Call.ACCEPT))
    assert u == Update(
        phase=State.SENT,
        resident=False,
        client=StageAdmitted(),
        accepted_events=0,
        effects=[],
        can_add_event=False,
        cleared=True,
    )


@scenario(start=Update(accepted_events=0))
def admission_to_a_closed_store_aborts_with_an_error(u: Update):
    u.close_workflow()
    assert emits(u.admit, AdmitFailed(error=ErrorKind.WORKFLOW_CLOSING))
    assert u == Update(
        phase=State.ABORTED,
        resident=True,
        client=WaitFailed(error=ErrorKind.WORKFLOW_CLOSING),
        accepted_events=0,
        can_add_event=False,
    )
    assert emits(u.admit)  # deduplicated: nothing changes


@scenario(start=Update(accepted_events=0))
def an_acceptance_after_close_aborts_instead(u: Update):
    u.admit()
    u.send()
    u.close_workflow()
    u.accept()
    assert u.phase == State.PROVISIONALLY_ABORTED
    assert emits(u.commit, Settled(call=Call.ABORT))
    assert u.phase == State.ABORTED
    assert u.client == WaitFailed(error=ErrorKind.WORKFLOW_CLOSING)
    assert u.accepted_events == 0


@scenario(start=Update(accepted_events=0))
def a_response_after_close_aborts_instead(u: Update):
    u.admit()
    u.send()
    u.accept()
    u.commit()
    u.close_workflow()
    u.respond(success=True)
    assert u.phase == State.PROVISIONALLY_ABORTED
    assert emits(u.commit, Settled(call=Call.ABORT))
    assert u == Update(
        phase=State.ABORTED,
        resident=True,
        client=StageCompleted(outcome=OutcomeKind.ABORT_FAILURE),
        accepted_events=1,
        effects=[],
        can_add_event=False,
    )


@scenario(start=Update(accepted_events=0))
def a_valid_rejection_completes_the_update(u: Update):
    u.admit()
    u.send()
    u.reject()
    assert emits(u.commit, Settled(call=Call.REJECT))
    assert u == Update(
        phase=State.COMPLETED,
        resident=False,
        client=StageCompleted(outcome=OutcomeKind.REJECTION),
        accepted_events=0,
        effects=[],
    )


@scenario(start=Update(accepted_events=0))
def a_rejection_after_close_still_completes_the_update(u: Update):
    u.admit()
    u.send()
    u.close_workflow()
    u.reject()
    assert emits(u.commit, Settled(call=Call.REJECT))
    assert u == Update(
        phase=State.COMPLETED,
        resident=False,
        client=StageCompleted(outcome=OutcomeKind.REJECTION),
        accepted_events=0,
        effects=[],
        can_add_event=False,
    )


@scenario(start=Update(accepted_events=0))
def a_message_in_the_wrong_state_is_invalid(u: Update):
    u.admit()
    assert rejects(u.respond(success=True), Rejection.INVALID_ARGUMENT)
    u.accept()
    u.commit()
    assert rejects(u.accept, Rejection.INVALID_ARGUMENT)
    assert rejects(u.reject, Rejection.INVALID_ARGUMENT)
    assert u.phase == State.ACCEPTED
