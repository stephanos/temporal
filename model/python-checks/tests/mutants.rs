//! Seeded source mutants of the protocol Model (fn-283.6): nineteen of the twenty protocol
//! source-only mutants of `../shared/protocol/activity/mutants.rs`, each one exact edit of
//! `protocol.py` ([`common::mutant_in`]) that leaves every `@invariant` and progress claim as
//! written.
//!
//! On the Rust harness's World, each mutant's reached graph differs from the healthy one (some
//! edge is added or lost), and the claims it refutes are pinned: every mutant refutes at least
//! one law. `wrong-expiry-fact`, the twentieth, needs `emit` and is
//! deferred.

mod common;

use std::collections::BTreeSet;

use common::{bind, compile, mutant, mutant_in, source};
use umpire_native::{Interpreter, Verdict};

/// The Rust harness's World (`mutants.rs:152`).
const WORLD: &str = "3/3,2,3,2";

/// The reached graph of `source` as `protocol.py` on [`WORLD`]: every edge rendered with its
/// states, inputs, outcome and facts, the refuted claims and the number of step failures.
fn graph(source: &str) -> (BTreeSet<String>, Vec<String>, usize) {
    let document = compile("protocol", source).into_document();
    let model = document.model.as_ref().unwrap_or_else(|| panic!("no Model"));
    let interpreter = Interpreter::new(model, &bind(model, WORLD))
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

/// The laws as written: the source from the first `@invariant` on.
fn laws(source: &str) -> &str {
    &source[source.find("@invariant").unwrap_or_else(|| panic!("no @invariant"))..]
}

/// The nineteen mutants, named as in Rust.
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
            "if countdown.expired(self.execution_budget):",
            "if False and countdown.expired(self.execution_budget):",
        ),
        (
            "wrong-local-priority",
            "def tick(",
            "def closed(",
            "elif countdown.expired(self.attempt_budget):",
            "elif False and countdown.expired(self.attempt_budget):",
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
const REFUTED: [(&str, &[&str]); 19] = [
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
        assert_eq!(laws(mutated), laws(&healthy), "{name}: laws changed");
        let (changed, refuted, failures) = graph(mutated);
        assert_ne!(changed, edges, "{name}: the mutant agreed with the healthy graph");
        assert_eq!(
            (refuted, failures),
            (expected.iter().map(|claim| (*claim).to_owned()).collect(), 0),
            "{name}"
        );
    }
}

/// A mutant whose text a later edit of `protocol.py` removed fails rather than equal the
/// healthy source.
#[test]
#[should_panic(expected = "the mutated text occurs 0 times, not once")]
fn a_mutant_whose_text_no_longer_occurs_fails() {
    mutant(&source("protocol"), "no such line\n", "");
}
