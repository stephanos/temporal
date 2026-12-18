//! Seeded source mutants of the protocol Model (fn-283.6, fn-332.1): the twenty protocol
//! source-only mutants of `archive/wasm-live/model/shared/protocol/activity/mutants.rs`, each one exact edit of
//! `protocol.py` ([`common::mutant_in`]) that touches no claim line ([`claim_lines`]). A
//! twenty-first, in `stdlib/deadlines.py`, swaps `StartToClose` and `Heartbeat` in `expiring`; the
//! `deadlines` scenarios catch it.
//!
//! On the Rust harness's World, each mutant's reached graph differs from the healthy one (some
//! edge, its facts included, is added or lost), and the claims it refutes are pinned. Every
//! mutant but `wrong-expiry-fact` refutes at least one law; no claim reads a fact, so scenarios
//! catch that one.
//!
//! The Update Model's seven seeded mutants (fn-332.2) are each one exact edit of `update.py`. Each
//! one's graph differs from the healthy one, and each refutes a named claim or fails a named
//! scenario of `tests_update.py`; both are pinned. The Update intent variant (fn-332.3) states four
//! behaviours that the server does not have, and its four refutations are pinned the same way.

mod common;

use std::collections::BTreeSet;
use std::ops::Range;

use common::{bind_world, compile, failing, failing_in, mutant, mutant_in, source};
use umpire_native::{Interpreter, Verdict};

/// The Rust harness's World (`mutants.rs:152`).
const WORLD: &str = "3/3,2,3,2";

/// The reached graph of `source` as `protocol.py` on [`WORLD`]: every edge rendered with its
/// states, inputs, outcome and facts, the refuted claims and the number of step failures.
fn graph(source: &str) -> (BTreeSet<String>, Vec<String>, usize) {
    explored("protocol", source, Some(WORLD))
}

/// [`graph`] of `source` as the project module `module` on `world` (`None`: no World).
fn explored(
    module: &str,
    source: &str,
    world: Option<&str>,
) -> (BTreeSet<String>, Vec<String>, usize) {
    let document = compile(module, source).into_document();
    let model = document.model.as_ref().unwrap_or_else(|| panic!("no Model"));
    let interpreter = Interpreter::new(model, &bind_world(model, world))
        .unwrap_or_else(|error| panic!("run error: {error:?}"));
    let exploration =
        interpreter.explore(Interpreter::BUDGET).unwrap_or_else(|error| panic!("{error:?}"));
    assert!(!exploration.counts().cut, "the exploration was cut");
    let states: Vec<_> = exploration.states().collect();
    let edges = exploration
        .transitions()
        .iter()
        .map(|edge| {
            format!(
                "{} --{} {} {}--> {}",
                interpreter.render_state(states[edge.source.0]),
                interpreter.render_entry(&interpreter.catalog()[edge.entry]),
                interpreter.render_outcome(edge.emitted.outcome),
                interpreter.render_facts(&edge.emitted.facts),
                interpreter.render_state(&edge.emitted.after),
            )
        })
        .collect();
    let refuted = exploration
        .claims()
        .iter()
        .filter(|claim| claim.verdict == Verdict::Refuted)
        .map(|claim| claim.name.clone())
        .collect();
    (edges, refuted, exploration.failures().len())
}

/// The lines of `source` that state or serve a claim: every `assert` statement (the step claims
/// and the preconditions), every `@property` and module-level function they read, and
/// everything from the first `@invariant` on.
fn claim_lines(source: &str) -> Vec<bool> {
    let lines: Vec<&str> = source.lines().collect();
    let indent = |line: &str| line.len() - line.trim_start().len();
    let blank_or_deeper = |line: &str, own: usize| line.trim().is_empty() || indent(line) > own;
    let mut claims = vec![false; lines.len()];
    let mut at = 0;
    while at < lines.len() {
        let line = lines[at];
        let trimmed = line.trim_start();
        let end = if trimmed.starts_with("@invariant") {
            Some(lines.len())
        } else if trimmed.starts_with("assert ") {
            // The statement runs until its brackets close.
            let (mut opened, mut closed, mut end) = (0, 0, at);
            loop {
                opened += lines[end].matches(['(', '[', '{']).count();
                closed += lines[end].matches([')', ']', '}']).count();
                end += 1;
                if closed >= opened || end == lines.len() {
                    break Some(end);
                }
            }
        } else if trimmed == "@property" || line.starts_with("def ") {
            let own = indent(line);
            let mut end = if trimmed == "@property" { at + 2 } else { at + 1 };
            while end < lines.len() && blank_or_deeper(lines[end], own) {
                end += 1;
            }
            while lines[end - 1].trim().is_empty() {
                end -= 1;
            }
            Some(end)
        } else {
            None
        };
        if let Some(end) = end {
            claims[at..end].fill(true);
            at = end;
        } else {
            at += 1;
        }
    }
    claims
}

/// The lines of `healthy` that `mutated` replaces, by common prefix and suffix; empty for an
/// insertion, which starts at the range's start.
fn touched(healthy: &str, mutated: &str) -> Range<usize> {
    let (old, new): (Vec<&str>, Vec<&str>) = (healthy.lines().collect(), mutated.lines().collect());
    let prefix = old.iter().zip(&new).take_while(|(a, b)| a == b).count();
    let suffix = old[prefix..]
        .iter()
        .rev()
        .zip(new[prefix..].iter().rev())
        .take_while(|(a, b)| a == b)
        .count();
    prefix..old.len() - suffix
}

/// Whether the edit from `healthy` to `mutated` leaves every claim line as written: it replaces
/// none, and inserts nothing inside one.
fn claims_untouched(healthy: &str, mutated: &str) -> bool {
    let claims = claim_lines(healthy);
    let range = touched(healthy, mutated);
    if range.is_empty() {
        let at = range.start;
        return at == 0 || at >= claims.len() || !(claims[at - 1] && claims[at]);
    }
    !claims[range].contains(&true)
}

/// The twenty mutants, named as in Rust.
#[expect(clippy::too_many_lines, reason = "one independently selected defect table")]
fn mutants(healthy: &str) -> Vec<(String, String)> {
    let mut mutants = Vec::new();
    for field in ["queued_budget", "attempt_budget", "execution_budget", "heartbeat_budget"] {
        let tick = format!("        self.{field} = countdown.tick(self.{field})\n");
        mutants.push((
            format!("frozen-{field}"),
            mutant_in(healthy, "def consume(", "@abstraction", &tick, ""),
        ));
        mutants.push((
            format!("uncleared-{field}"),
            mutant_in(
                healthy,
                "def close(",
                "def consume(",
                &format!("self.{field} = None"),
                &format!("self.{field} = 1"),
            ),
        ));
    }
    for (name, begin, end, original, replacement) in [
        (
            "erased-queued-budget",
            "def retry(",
            "def close(",
            "self.queued_budget = countdown.arm(World.schedule_to_start)",
            "self.queued_budget = None",
        ),
        (
            "erased-execution-budget",
            "def record_heartbeat(",
            "def respond_canceled(",
            "        self.heartbeat_budget = countdown.arm(World.heartbeat_timeout)\n",
            "        self.heartbeat_budget = countdown.arm(World.heartbeat_timeout)\n        self.execution_budget = None\n",
        ),
        (
            "erased-attempt-budget",
            "def poll(",
            "def respond_completed(",
            "self.attempt_budget = countdown.arm(World.start_to_close)",
            "self.attempt_budget = None",
        ),
        (
            "erased-heartbeat-budget",
            "def poll(",
            "def respond_completed(",
            "self.heartbeat_budget = countdown.arm(World.heartbeat_timeout)",
            "self.heartbeat_budget = None",
        ),
        (
            "wrong-retry-waiting-reset",
            "def retry(",
            "def close(",
            "countdown.arm(World.schedule_to_start)",
            "countdown.arm(None if World.schedule_to_start is None else 1)",
        ),
        (
            "replenished-spanning-budget",
            "def retry(",
            "def close(",
            "        self.attempt += 1\n",
            "        self.attempt += 1\n        self.execution_budget = countdown.arm(World.schedule_to_close)\n",
        ),
        (
            "wrong-heartbeat-reset",
            "def record_heartbeat(",
            "def respond_canceled(",
            "countdown.arm(World.heartbeat_timeout)",
            "countdown.arm(None if World.heartbeat_timeout is None else 1)",
        ),
        (
            "wrong-global-priority",
            "def tick(",
            "def closed(",
            "schedule_to_close=self.execution_budget,",
            "schedule_to_close=1,",
        ),
        (
            "wrong-local-priority",
            "def tick(",
            "def closed(",
            "start_to_close=self.attempt_budget,",
            "start_to_close=1,",
        ),
        (
            "wrong-expiry-fact",
            "def tick(",
            "def closed(",
            "emit(Expired(timeout=expiry))",
            "emit(Expired(timeout=TimeoutType.HEARTBEAT if expiry == TimeoutType.START_TO_CLOSE else expiry))",
        ),
        (
            "wrong-pending-timeout-outcome",
            "def attempt_expired(",
            "def retry(",
            "Terminal.TIMED_OUT",
            "Terminal.CANCELED",
        ),
        (
            "wrong-pending-failure-outcome",
            "def respond_failed(",
            "def record_heartbeat(",
            "Terminal.FAILED",
            "Terminal.CANCELED",
        ),
    ] {
        mutants.push((name.to_owned(), mutant_in(healthy, begin, end, original, replacement)));
    }
    mutants
}

/// The claims each mutant refutes on [`WORLD`], in the order the Model declares them.
const REFUTED: [(&str, &[&str]); 20] = [
    ("frozen-queued_budget", &["every_live_budget_descends"]),
    ("uncleared-queued_budget", &["exact_budget_arming"]),
    ("frozen-attempt_budget", &["every_live_budget_descends"]),
    ("uncleared-attempt_budget", &["exact_budget_arming"]),
    ("frozen-execution_budget", &["every_live_budget_descends"]),
    ("uncleared-execution_budget", &["exact_budget_arming"]),
    ("frozen-heartbeat_budget", &["every_live_budget_descends"]),
    ("uncleared-heartbeat_budget", &["exact_budget_arming"]),
    ("erased-queued-budget", &["exact_budget_arming", "retry_rearms_queue_preserves_execution"]),
    ("erased-execution-budget", &["heartbeat_resets_only_its_interval", "exact_budget_arming"]),
    ("erased-attempt-budget", &["exact_budget_arming"]),
    ("erased-heartbeat-budget", &["exact_budget_arming"]),
    ("wrong-retry-waiting-reset", &["retry_rearms_queue_preserves_execution"]),
    (
        "replenished-spanning-budget",
        &["every_live_budget_descends", "spanning_budget_never_increases"],
    ),
    ("wrong-heartbeat-reset", &["heartbeat_resets_only_its_interval"]),
    ("wrong-global-priority", &["execution_expiry_dominates", "positive_bounded_budgets"]),
    (
        "wrong-local-priority",
        &["local_expiry_priority_retains_its_cause", "positive_bounded_budgets"],
    ),
    ("wrong-expiry-fact", &[]),
    (
        "wrong-pending-timeout-outcome",
        &["pending_expiry_is_not_acknowledgement", "pending_failure_is_not_acknowledgement"],
    ),
    ("wrong-pending-failure-outcome", &["pending_failure_is_not_acknowledgement"]),
];

#[test]
fn every_mutant_differs_from_the_healthy_graph_and_refutes_its_laws() {
    let healthy = source("protocol");
    let (edges, refuted, failures) = graph(&healthy);
    assert_eq!((refuted.len(), failures), (0, 0), "the healthy Model: {refuted:?}");
    let mutants = mutants(&healthy);
    let names: Vec<&str> = mutants.iter().map(|(name, _)| name.as_str()).collect();
    let pinned: Vec<&str> = REFUTED.iter().map(|(name, _)| *name).collect();
    assert_eq!(names, pinned);
    for ((name, mutated), (_, expected)) in mutants.iter().zip(REFUTED) {
        assert!(claims_untouched(&healthy, mutated), "{name}: the edit touches a claim");
        let (changed, refuted, failures) = graph(mutated);
        assert_ne!(changed, edges, "{name}: the mutant agreed with the healthy graph");
        assert_eq!(
            (refuted, failures),
            (expected.iter().map(|claim| (*claim).to_owned()).collect(), 0),
            "{name}"
        );
    }
}

/// `wrong-expiry-fact` refutes no law, since no claim reads a fact; a scenario catches it. Over
/// every group, only the pending `StartToClose` expiry's `emits` fails on it.
#[test]
fn a_scenario_fails_on_the_wrong_expiry_fact() {
    let (_, mutated) = mutants(&source("protocol"))
        .into_iter()
        .find(|(name, _)| name == "wrong-expiry-fact")
        .unwrap_or_else(|| panic!("no wrong-expiry-fact"));
    assert_eq!(
        failing(&[("protocol.py", &mutated)]),
        [
            "tests_protocol.py::a_pending_start_to_close_expiry_times_out",
            "tests_protocol.py::a_heartbeating_attempt_expires_start_to_close",
            "tests_protocol.py::a_simultaneous_expiry_is_start_to_close_by_priority",
        ]
    );
}

/// The guard refuses an edit of a step claim, of a property a claim reads, of the protocol's
/// `cause` and of an invariant, and admits an edit of an action's effect.
#[test]
fn the_claim_guard_refuses_edits_of_claims() {
    let healthy = source("protocol");
    for (original, replacement) in [
        (", \"heartbeat resets only its interval\"", ", \"heartbeat resets\""),
        ("            and self.attempt_budget is None\n", ""),
        ("        return Failure.HEARTBEAT\n", "        return Failure.START_TO_CLOSE\n"),
        ("        assert 1 <= self.attempt <= World.maximum_attempts\n", ""),
    ] {
        let edited = mutant(&healthy, original, replacement);
        assert!(!claims_untouched(&healthy, &edited), "{original:?}");
    }
    let effect =
        mutant_in(&healthy, "def retry(", "def close(", "self.attempt += 1", "self.attempt += 0");
    assert!(claims_untouched(&healthy, &effect));
}

/// `stdlib/deadlines.py` with `StartToClose` and `Heartbeat` swapped in `expiring`'s priority. Both
/// Models' `tick` and claims read the same order, so no claim refutes it and the refinement
/// still holds; the simultaneous-expiry scenarios of both Models fail on it.
#[test]
fn the_simultaneous_expiry_scenarios_fail_on_a_swapped_priority() {
    let swapped = mutant(
        &common::read("stdlib/deadlines.py"),
        "    if countdown.expired(start_to_close):\n        return TimeoutType.START_TO_CLOSE\n    if countdown.expired(heartbeat):\n        return TimeoutType.HEARTBEAT\n",
        "    if countdown.expired(heartbeat):\n        return TimeoutType.HEARTBEAT\n    if countdown.expired(start_to_close):\n        return TimeoutType.START_TO_CLOSE\n",
    );
    assert_eq!(failing(&[]), Vec::<String>::new(), "the healthy project");
    assert_eq!(
        failing(&[("stdlib/deadlines.py", &swapped)]),
        [
            "tests_activity.py::a_simultaneous_expiry_is_start_to_close_by_priority",
            "tests_protocol.py::a_simultaneous_expiry_is_start_to_close_by_priority",
        ]
    );
}

/// A mutant whose text a later edit of `protocol.py` removed fails rather than equal the
/// healthy source.
#[test]
#[should_panic(expected = "the mutated text occurs 0 times, not once")]
fn a_mutant_whose_text_no_longer_occurs_fails() {
    mutant(&source("protocol"), "no such line\n", "");
}

/// The Update Model's mutants: each is one exact edit of `update.py` in the method named.
fn update_mutants(healthy: &str) -> Vec<(&'static str, String)> {
    [
        (
            "unguarded-rollback",
            "def restore(",
            "def commit_local_state_stays_inside_a_commit(",
            "        if self.phase == guard:\n            self.phase = e.prev\n",
            "        if self.phase == guard or self.phase != guard:\n            self.phase = e.prev\n",
        ),
        (
            "reversed-commit",
            "def commit(",
            "def rollback(",
            "            at = i\n            if at < len(self.effects):\n",
            "            at = len(self.effects) - 1 - i\n            if at >= 0:\n",
        ),
        (
            "immediate-abort-accepted",
            "def abort_accepted(",
            "def clear(",
            "buffered=True",
            "buffered=False",
        ),
        (
            "clear-aborts-provisionally-aborted",
            "def abort_result(",
            "def settle(",
            "        if self.phase in UNABORTABLE:\n",
            "        if reason == AbortReason.REGISTRY_CLEARED and self.phase == Phase.PROVISIONALLY_ABORTED:\n            return CLEARED\n        if self.phase in UNABORTABLE:\n",
        ),
        (
            "swapped-close-errors",
            "def abort_result(",
            "def settle(",
            "if reason == AbortReason.WORKFLOW_CONTINUING:",
            "if reason == AbortReason.WORKFLOW_COMPLETED:",
        ),
        (
            "cleared-update-keeps-its-stage",
            "def settle_abort(",
            "def complete(",
            "self.client if accepted and result == CLEARED else result",
            "self.client if result == CLEARED else result",
        ),
        (
            "acceptance-written-twice",
            "def settle(",
            "def settle_abort(",
            "self.accepted_events += 1",
            "self.accepted_events += 2",
        ),
    ]
    .into_iter()
    .map(|(name, begin, end, original, replacement)| {
        (name, mutant_in(healthy, begin, end, original, replacement))
    })
    .collect()
}

/// What each Update mutant refutes, and the scenarios of `tests_update.py` it fails.
const UPDATE_KILLS: [(&str, &[&str], &[&str]); 7] = [
    (
        "unguarded-rollback",
        &["settled_is_final"],
        &["tests_update.py::a_size_limit_termination_aborts_an_unpersisted_acceptance"],
    ),
    (
        "reversed-commit",
        &[],
        &[
            "tests_update.py::accept_and_respond_commit_in_registration_order",
            "tests_update.py::accept_then_abort_accepted_commit_a_failure",
            "tests_update.py::a_trailing_response_after_close_queues_three_callbacks",
        ],
    ),
    (
        "immediate-abort-accepted",
        &[],
        &[
            "tests_update.py::accept_then_abort_accepted_commit_a_failure",
            "tests_update.py::a_persistence_error_leaves_the_aborted_acceptance_detached_in_sent",
        ],
    ),
    (
        "clear-aborts-provisionally-aborted",
        &[
            "a_cleared_update_reports_aborted_by_server_unless_accepted",
            "clear_skips_a_settled_or_provisionally_aborted_update",
        ],
        &["tests_update.py::a_persistence_error_leaves_the_aborted_acceptance_detached_in_sent"],
    ),
    (
        "swapped-close-errors",
        &[
            "an_abort_reports_its_reason_state_matrix_entry",
            "a_terminated_update_reports_its_reason_state_matrix_entry",
        ],
        &[
            "tests_update.py::admission_to_a_closed_store_aborts_with_an_error",
            "tests_update.py::an_acceptance_after_close_aborts_instead",
            "tests_update.py::a_continuing_workflow_aborts_a_sent_update_with_workflow_closing",
            "tests_update.py::a_completed_workflow_aborts_a_sent_update_with_an_error",
        ],
    ),
    (
        "cleared-update-keeps-its-stage",
        &[
            "an_abort_reports_its_reason_state_matrix_entry",
            "a_cleared_update_reports_aborted_by_server_unless_accepted",
        ],
        &[
            "tests_update.py::clearing_a_sent_update_aborts_it_by_server",
            "tests_update.py::a_failed_task_aborts_an_unsent_update_by_server",
        ],
    ),
    (
        "acceptance-written-twice",
        &["acceptance_is_written_once"],
        &[
            "tests_update.py::accept_and_respond_commit_in_registration_order",
            "tests_update.py::accept_then_abort_accepted_commit_a_failure",
            "tests_update.py::clearing_an_accepted_update_still_reports_accepted",
            "tests_update.py::a_response_after_close_aborts_instead",
            "tests_update.py::a_message_in_the_wrong_state_is_invalid",
            "tests_update.py::a_trailing_response_after_close_queues_three_callbacks",
            "tests_update.py::a_completed_workflow_fails_an_accepted_update",
        ],
    ),
];

#[test]
fn every_update_mutant_differs_and_is_caught() {
    let healthy = source("update");
    let (edges, refuted, failures) = explored("update", &healthy, None);
    assert_eq!((refuted.len(), failures), (0, 0), "the healthy Model: {refuted:?}");
    let mutants = update_mutants(&healthy);
    assert_eq!(mutants.len(), UPDATE_KILLS.len());
    let mut actual = Vec::new();
    let mut expected = Vec::new();
    for ((name, mutated), (pinned, laws, scenarios)) in mutants.iter().zip(UPDATE_KILLS) {
        assert_eq!(*name, pinned);
        let (changed, refuted, failures) = explored("update", mutated, None);
        assert_ne!(changed, edges, "{name}: the mutant agreed with the healthy graph");
        let failed = failing_in(&[("update.py", mutated)], |file| file == "tests_update.py");
        assert!(!refuted.is_empty() || !failed.is_empty(), "{name}: survives");
        actual.push((*name, refuted, failures, failed));
        let laws = laws.iter().map(|claim| (*claim).to_owned()).collect();
        let scenarios = scenarios.iter().map(|test| (*test).to_owned()).collect();
        expected.push((pinned, laws, 0, scenarios));
    }
    assert_eq!(actual, expected);
}

/// `update_intent.py` states four behaviours that the server's Update API does not have, so its
/// checker refutes exactly those claims and no healthy one (fn-332.3). `conformance/update` replays
/// each refutation against the package.
#[test]
fn the_update_intent_variant_refutes_exactly_its_four_claims() {
    let (_, mut refuted, failures) = explored("update_intent", &source("update_intent"), None);
    assert_eq!(failures, 0);
    refuted.sort();
    assert_eq!(
        refuted,
        [
            "aborted_leaves_registry",
            "no_delivered_waiter_left_behind",
            "no_waiter_left_behind",
            "rejection_reported_distinctly"
        ]
    );
}
