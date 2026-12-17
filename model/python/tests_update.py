"""The Update's named paths, each one `.3` drives against `service/history/workflow/update`.

Every scenario starts with no Update and an open store. A scenario marked "package" is a call
sequence the package admits and its Go tests make, but no server caller does; the others follow
the Update API and RespondWorkflowTaskCompleted (see README.md).
"""

from umpire import Rejection, emits, rejects, scenario

from update import (
    AbortReason,
    AdmitFailed,
    Call,
    ErrorKind,
    OutcomeKind,
    Phase,
    RolledBack,
    Settled,
    StageAccepted,
    StageAdmitted,
    StageCompleted,
    Update,
    WaitFailed,
)


@scenario(start=Update(accepted_events=0))
def accept_and_respond_commit_in_registration_order(u: Update):
    u.admit(immediate=True)
    u.send()
    u.accept()
    u.respond(success=True)
    assert u.phase == Phase.PROVISIONALLY_COMPLETED
    assert u.client == StageAdmitted()
    assert emits(u.commit, Settled(call=Call.ACCEPT), Settled(call=Call.RESPOND))
    assert u == Update(
        phase=Phase.COMPLETED,
        resident=False,
        client=StageCompleted(outcome=OutcomeKind.SUCCESS),
        accepted_events=1,
        effects=[],
    )


@scenario(start=Update(accepted_events=0))
def accept_then_abort_accepted_commit_a_failure(u: Update):
    u.admit(immediate=True)
    u.send()
    u.accept()
    u.close_workflow()
    u.abort_accepted()
    assert emits(u.commit, Settled(call=Call.ACCEPT), Settled(call=Call.ABORT))
    assert u == Update(
        phase=Phase.ABORTED,
        resident=True,
        client=StageCompleted(outcome=OutcomeKind.ABORT_FAILURE),
        accepted_events=1,
        effects=[],
        can_add_event=False,
    )


@scenario(start=Update(accepted_events=0))
def a_rolled_back_acceptance_from_admitted_restores_admitted(u: Update):
    u.admit(immediate=True)
    u.accept()
    assert emits(u.rollback, RolledBack(call=Call.ACCEPT))
    assert u == Update(
        phase=Phase.ADMITTED, resident=True, accepted_events=0, effects=[]
    )


@scenario(start=Update(accepted_events=0))
def a_rolled_back_acceptance_from_sent_restores_sent(u: Update):
    u.admit(immediate=True)
    u.send()
    u.accept()
    assert emits(u.rollback, RolledBack(call=Call.ACCEPT))
    assert u == Update(phase=Phase.SENT, resident=True, accepted_events=0, effects=[])


@scenario(start=Update(accepted_events=0))
def clearing_a_sent_update_aborts_it_by_server(u: Update):
    u.admit(immediate=True)
    u.send()
    u.clear()
    assert u == Update(
        phase=Phase.ABORTED,
        resident=False,
        client=WaitFailed(error=ErrorKind.ABORTED_BY_SERVER),
        accepted_events=0,
        cleared=True,
    )
    assert rejects(u.rollback)  # nothing buffered
    assert rejects(u.admit(immediate=True))  # the lifetime is over


@scenario(start=Update(accepted_events=0))
def clearing_an_accepted_update_still_reports_accepted(u: Update):
    u.admit(immediate=True)
    u.send()
    u.accept()
    u.commit()
    assert u.client == StageAccepted()
    u.clear()
    assert u == Update(
        phase=Phase.ABORTED,
        resident=False,
        client=StageAccepted(),
        accepted_events=1,
        cleared=True,
    )


# Current server behaviour, pinned as such: the detached handle's waiters are never woken.
@scenario(start=Update(accepted_events=0))
def a_persistence_error_leaves_the_aborted_acceptance_detached_in_sent(u: Update):
    u.admit(immediate=True)
    u.send()
    u.accept()
    u.close_workflow()
    u.abort_accepted()
    assert u.phase == Phase.PROVISIONALLY_ABORTED
    u.clear()
    assert u.phase == Phase.PROVISIONALLY_ABORTED  # skipped by RegistryCleared
    assert rejects(u.commit)
    assert emits(u.rollback, RolledBack(call=Call.ABORT), RolledBack(call=Call.ACCEPT))
    assert u == Update(
        phase=Phase.SENT,
        resident=False,
        client=StageAdmitted(),
        accepted_events=0,
        effects=[],
        can_add_event=False,
        cleared=True,
    )


# Package: the Update API checks the run before admitting (updateworkflow/api.go:121).
@scenario(start=Update(accepted_events=0))
def admission_to_a_closed_store_aborts_with_an_error(u: Update):
    u.close_workflow()
    assert emits(u.admit(immediate=True), AdmitFailed(error=ErrorKind.WORKFLOW_CLOSING))
    assert u == Update(
        phase=Phase.ABORTED,
        resident=True,
        client=WaitFailed(error=ErrorKind.WORKFLOW_CLOSING),
        accepted_events=0,
        can_add_event=False,
    )
    assert emits(u.admit(immediate=True))  # deduplicated: nothing changes


@scenario(start=Update(accepted_events=0))
def an_acceptance_after_close_aborts_instead(u: Update):
    u.admit(immediate=True)
    u.send()
    u.close_workflow()
    u.accept()
    assert u.phase == Phase.PROVISIONALLY_ABORTED
    assert emits(u.commit, Settled(call=Call.ABORT))
    assert u.phase == Phase.ABORTED
    assert u.client == WaitFailed(error=ErrorKind.WORKFLOW_CLOSING)
    assert u.accepted_events == 0


@scenario(start=Update(accepted_events=0))
def a_response_after_close_aborts_instead(u: Update):
    u.admit(immediate=True)
    u.send()
    u.accept()
    u.commit()
    u.close_workflow()
    u.respond(success=True)
    assert u.phase == Phase.PROVISIONALLY_ABORTED
    assert emits(u.commit, Settled(call=Call.ABORT))
    assert u == Update(
        phase=Phase.ABORTED,
        resident=True,
        client=StageCompleted(outcome=OutcomeKind.ABORT_FAILURE),
        accepted_events=1,
        effects=[],
        can_add_event=False,
    )


@scenario(start=Update(accepted_events=0))
def a_valid_rejection_completes_the_update(u: Update):
    u.admit(immediate=True)
    u.send()
    u.reject()
    assert emits(u.commit, Settled(call=Call.REJECT))
    assert u == Update(
        phase=Phase.COMPLETED,
        resident=False,
        client=StageCompleted(outcome=OutcomeKind.REJECTION),
        accepted_events=0,
        effects=[],
    )


@scenario(start=Update(accepted_events=0))
def a_rejection_after_close_still_completes_the_update(u: Update):
    u.admit(immediate=True)
    u.send()
    u.close_workflow()
    u.reject()
    assert emits(u.commit, Settled(call=Call.REJECT))
    assert u == Update(
        phase=Phase.COMPLETED,
        resident=False,
        client=StageCompleted(outcome=OutcomeKind.REJECTION),
        accepted_events=0,
        effects=[],
        can_add_event=False,
    )


# Package: within a workflow task the caller fails the task instead of continuing (below).
@scenario(start=Update(accepted_events=0))
def a_message_in_the_wrong_state_is_invalid(u: Update):
    u.admit(immediate=True)
    assert rejects(u.respond(success=True), Rejection.INVALID_ARGUMENT)
    u.accept()
    u.commit()
    assert rejects(u.accept, Rejection.INVALID_ARGUMENT)
    assert rejects(u.reject, Rejection.INVALID_ARGUMENT)
    assert u.phase == Phase.ACCEPTED


# Package: the Update API admits over `effect.Immediate`; the Go test cancels a buffered Admit.
@scenario(start=Update(accepted_events=0))
def a_buffered_admission_commits_or_rolls_back(u: Update):
    u.admit(immediate=False)
    assert u.phase == Phase.PROVISIONALLY_ADMITTED
    assert rejects(u.accept, Rejection.INVALID_ARGUMENT)
    assert emits(u.rollback, RolledBack(call=Call.ADMIT))
    assert u == Update(
        phase=Phase.CREATED, resident=True, accepted_events=0, effects=[]
    )
    assert rejects(u.accept, Rejection.INVALID_ARGUMENT)
    u.admit(immediate=False)
    assert emits(u.commit, Settled(call=Call.ADMIT))
    assert u == Update(
        phase=Phase.ADMITTED, resident=True, accepted_events=0, effects=[]
    )


@scenario(start=Update(accepted_events=0))
def a_duplicate_acceptance_fails_the_task_and_aborts_the_sent_update(u: Update):
    u.admit(immediate=True)
    u.send()
    u.accept()
    assert rejects(u.accept, Rejection.INVALID_ARGUMENT)
    u.rollback()  # api.go:506
    u.abort(reason=AbortReason.WORKFLOW_TASK_FAILED)  # api.go:510
    assert u == Update(
        phase=Phase.ABORTED,
        resident=True,
        client=WaitFailed(error=ErrorKind.TASK_FAILED),
        accepted_events=0,
        effects=[],
    )


@scenario(start=Update(accepted_events=0))
def a_size_limit_termination_aborts_an_unpersisted_acceptance(u: Update):
    u.admit(immediate=True)
    u.send()
    u.accept()
    u.force_terminate()
    assert u.phase == Phase.ABORTED
    assert rejects(u.commit)
    assert emits(u.rollback, RolledBack(call=Call.ACCEPT))
    assert u == Update(
        phase=Phase.ABORTED,
        resident=False,
        client=StageCompleted(outcome=OutcomeKind.ABORT_FAILURE),
        accepted_events=0,
        effects=[],
        cleared=True,
    )


@scenario(start=Update(accepted_events=0))
def a_trailing_response_after_close_queues_three_callbacks(u: Update):
    u.admit(immediate=True)
    u.send()
    u.accept()
    u.respond(success=True)
    u.close_workflow()
    u.respond(success=True)  # a message after the close command aborts (:537)
    assert len(u.effects) == 3
    assert emits(
        u.commit,
        Settled(call=Call.ACCEPT),
        Settled(call=Call.RESPOND),
        Settled(call=Call.ABORT),
    )
    assert u == Update(
        phase=Phase.COMPLETED,
        resident=False,
        client=StageCompleted(outcome=OutcomeKind.SUCCESS),
        accepted_events=1,
        effects=[],
        can_add_event=False,
    )


@scenario(start=Update(accepted_events=0))
def a_continuing_workflow_aborts_a_sent_update_with_workflow_closing(u: Update):
    u.admit(immediate=True)
    u.send()
    u.abort(reason=AbortReason.WORKFLOW_CONTINUING)
    assert u.client == WaitFailed(error=ErrorKind.WORKFLOW_CONTINUING)


@scenario(start=Update(accepted_events=0))
def a_completed_workflow_aborts_a_sent_update_with_an_error(u: Update):
    u.admit(immediate=True)
    u.send()
    u.abort(reason=AbortReason.WORKFLOW_COMPLETED)
    assert u.client == WaitFailed(error=ErrorKind.WORKFLOW_CLOSING)


@scenario(start=Update(accepted_events=0))
def a_completed_workflow_fails_an_accepted_update(u: Update):
    u.admit(immediate=True)
    u.send()
    u.accept()
    u.commit()
    u.abort(reason=AbortReason.WORKFLOW_COMPLETED)
    assert u.client == StageCompleted(outcome=OutcomeKind.ABORT_FAILURE)


@scenario(start=Update(accepted_events=0))
def a_failed_task_aborts_an_unsent_update_by_server(u: Update):
    u.admit(immediate=True)
    u.abort(reason=AbortReason.WORKFLOW_TASK_FAILED)
    assert u.client == WaitFailed(error=ErrorKind.ABORTED_BY_SERVER)
