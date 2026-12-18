//! The Python Models of `model/python` on their selected Worlds: the v1 interpreter and TLC
//! agree, as the framework's P1 gate checks the Kettle (`umpire-cli` `tests/main/gate.rs`).
//!
//! - Each case lowers its Model with the project's `stdlib/` imports, passes `validate()`, and the
//!   interpreter reaches the pinned states and edges with every claim holding.
//! - The edges include the stale `NOT_FOUND` answers of the owner's 2026-12-10 decision
//!   (`respond_completed`, `respond_failed` or `record_heartbeat` naming another attempt).
//!   Without them each graph has the Rust Model's edge count, which the case pins too.
//! - With `UMPIRE_BACKENDS=require` (nextest's `jvm` group; outside nextest
//!   `UMPIRE_TLC_UNGROUPED=1`), TLC checks the emitted module too: the same class, the same
//!   reached states and the same verdict per claim. Each such case writes TLC's output and the
//!   comparison to `model/python/.umpire/evidence/agreement/<case>.txt`.
//!
//! A World is written as in [`common`]. The Update Model has no World and no stale answers, so its
//! case binds none and its edge count is the same with and without them.

mod common;

use std::collections::BTreeMap;
use std::fs;

use common::{bind_world, framework_root, lower, project_root};
use umpire_compare::{Class, Tlc, TlcOutcome, Verdict, check};
use umpire_ir::model_hash;
use umpire_native::Interpreter;

const ACTIVITY: Model = Model {
    module: "activity",
    claims: &[
        "started_cancel_is_pending",
        "pending_retryable_failure_fails",
        "pending_nonretryable_failure_fails",
        "ordinary_retry_rearms",
        "ordinary_retry_at_cap_fails",
        "ordinary_nonretryable_failure_fails",
        "heartbeat_preserves_attempt_and_global",
        "tick_descends_and_expires",
        "countdowns_decrement",
        "tick_priority",
        "policy_in_range",
        "attempt_within_policy",
        "countdowns_within_budget",
        "deadline_arming",
        "pending_is_cooperative",
        "terminal_remains",
        "closed_rejects",
        "global_never_replenished",
        "attempt_changes_only_on_retry",
        "eventually_closed",
        "running_failure_is_accepted",
    ],
};

const PROTOCOL: Model = Model {
    module: "protocol",
    claims: &[
        "cancellation_request_preserves_running_timers",
        "heartbeat_resets_only_its_interval",
        "every_live_budget_descends",
        "execution_expiry_dominates",
        "local_expiry_priority_retains_its_cause",
        "pending_expiry_is_not_acknowledgement",
        "selected_attempts",
        "outcome_and_pending_are_distinct",
        "exact_budget_arming",
        "positive_bounded_budgets",
        "terminal_is_final",
        "rejection_preserves_full_state",
        "attempt_changes_only_by_retry",
        "retry_rearms_queue_preserves_execution",
        "spanning_budget_never_increases",
        "pending_failure_is_not_acknowledgement",
        "running_failure_is_accepted",
    ],
};

const UPDATE: Model = Model {
    module: "update",
    claims: &[
        "an_abort_reports_its_reason_state_matrix_entry",
        "a_task_failure_spares_an_accepted_update",
        "a_cleared_update_reports_aborted_by_server_unless_accepted",
        "clear_skips_a_settled_or_provisionally_aborted_update",
        "a_terminated_update_reports_its_reason_state_matrix_entry",
        "commit_local_state_stays_inside_a_commit",
        "settled_is_final",
        "acceptance_is_written_once",
        "acceptance_outlives_early_errors",
    ],
};

#[test]
fn activity_default() {
    agree(&ACTIVITY, Some("3/1,1,none,none"), 21, 168, 96);
}

#[test]
fn activity_all_three() {
    agree(&ACTIVITY, Some("3/3,3,3,3"), 87, 1347, 747);
}

#[test]
fn activity_short_attempt_under_global() {
    agree(&ACTIVITY, Some("3/3,1,3,none"), 45, 570, 306);
}

#[test]
fn activity_heartbeat_only() {
    agree(&ACTIVITY, Some("3/none,none,none,2"), 27, 276, 156);
}

#[test]
fn protocol_default() {
    agree(&PROTOCOL, Some("2/1,1,none,none"), 23, 116, 80);
}

#[test]
fn protocol_all_three() {
    agree(&PROTOCOL, Some("3/3,3,3,3"), 90, 1350, 750);
}

#[test]
fn protocol_no_waiting_deadline() {
    agree(&PROTOCOL, Some("2/none,3,3,2"), 59, 552, 372);
}

#[test]
fn protocol_short_attempt_under_global() {
    agree(&PROTOCOL, Some("3/3,1,3,none"), 69, 818, 442);
}

#[test]
fn update_default() {
    agree(&UPDATE, None, 137, 636, 636);
}

/// A Model file of the project and the names of its claims, every one expected to hold.
struct Model {
    module: &'static str,
    claims: &'static [&'static str],
}

/// Checks `model` on `world` (`None` for a Model without one): the pinned counts and verdicts,
/// and TLC's agreement when required. `rust_edges` is the edge count without the stale answers.
fn agree(model: &Model, world: Option<&str>, states: usize, edges: usize, rust_edges: usize) {
    let label = format!("{} {}", model.module, world.unwrap_or("default"));
    let lowered = lower(model.module);
    let binding = bind_world(&lowered, world);

    let interpreter = Interpreter::new(&lowered, &binding)
        .unwrap_or_else(|error| panic!("{label}: run error: {error:?}"));
    let exploration = interpreter
        .explore(Interpreter::BUDGET)
        .unwrap_or_else(|error| panic!("{label}: {error:?}"));
    let counts = exploration.counts();
    assert!(!counts.cut, "{label}: the exploration was cut");
    assert_eq!((counts.reached, counts.emitted), (states, edges), "{label}: states and edges");
    let late = exploration
        .transitions()
        .iter()
        .filter(|edge| {
            let entry = interpreter.render_entry(&interpreter.catalog()[edge.entry]);
            let answer = entry.starts_with("Worker.respond_completed(")
                || entry.starts_with("Worker.respond_failed(")
                || entry.starts_with("Worker.record_heartbeat(");
            answer && interpreter.render_outcome(edge.emitted.outcome) == "NOT_FOUND"
        })
        .count();
    assert_eq!(counts.emitted - late, rust_edges, "{label}: edges without the stale answers");

    let expected: BTreeMap<String, Verdict> =
        model.claims.iter().map(|claim| ((*claim).to_owned(), Verdict::Verified)).collect();
    let tlc = tlc_required()
        .then(|| Tlc::discover(&framework_root()).unwrap_or_else(|error| panic!("TLC: {error}")));
    let report = check(&lowered, &binding, tlc.as_ref(), Interpreter::BUDGET)
        .unwrap_or_else(|error| panic!("{label}: {error}"));
    let run = &report.interpreter;
    assert_eq!(run.class, Class::Complete, "{label}: interpreter {}", run.detail);
    assert_eq!(run.states.len(), states, "{label}: interpreter states");
    assert_eq!(run.verdicts, expected, "{label}: interpreter verdicts");

    let checked = match &report.tlc {
        TlcOutcome::Checked(checked) => checked,
        TlcOutcome::Skipped => return,
        TlcOutcome::NotRun => panic!("{label}: TLC did not run"),
    };
    let summary = &checked.summary;
    let hash = model_hash(&lowered).map_or_else(|_| panic!("canonical"), |hash| hash.to_string());
    let directory = project_root().join(".umpire/evidence/agreement");
    fs::create_dir_all(&directory).unwrap_or_else(|error| panic!("{error}"));
    let file = directory.join(format!(
        "{}-{}.txt",
        model.module,
        world.unwrap_or("default").replace(['/', ','], "_")
    ));
    let evidence = format!("{label} ({hash})\n{}==== comparison ====\n{summary}", checked.evidence);
    fs::write(&file, evidence).unwrap_or_else(|error| panic!("{}: {error}", file.display()));
    let tlc = &checked.run;
    assert_eq!(tlc.class, Class::Complete, "{label}: TLC {}\n{summary}", tlc.detail);
    assert!(checked.agreement.agrees(), "{label}: {:?}\n{summary}", checked.agreement);
    assert_eq!(tlc.states, run.states, "{label}: reached states\n{summary}");
    assert_eq!(tlc.verdicts, expected, "{label}: TLC verdicts\n{summary}");
}

/// Whether TLC must run: `UMPIRE_BACKENDS=require`, admitted only in nextest's `jvm` group.
#[expect(clippy::print_stderr, reason = "a default run notes that the TLC check was skipped")]
fn tlc_required() -> bool {
    if std::env::var("UMPIRE_BACKENDS").as_deref() != Ok("require") {
        eprintln!("skipping TLC: set UMPIRE_BACKENDS=require to run the pinned TLC");
        return false;
    }
    umpire_tlc::test_group::admit().unwrap_or_else(|refusal| panic!("{refusal}"));
    true
}
