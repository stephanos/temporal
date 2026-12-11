//! The protocol Model refines the feature Model `Activity` (fn-283.6): its `@abstraction` maps
//! every protocol state to an `Activity` state, client actions correspond by `Actor.method`, and
//! a System step either stutters or matches an `Activity` System step. Ported from
//! `../feature/activity/refinement_checks.rs`, whose direction it keeps.
//!
//! - Each of the twelve selected Worlds of `../shared/protocol/activity/tests.rs` holds, with
//!   its edge and stutter counts pinned. The stutters are exactly the rejected stale
//!   `Matching.poll` edges, which `Activity` rejects too, as a System step that changes nothing.
//! - Each control is one exact edit of `protocol.py`, its `@abstraction` or its step, refuted
//!   with a pinned action and kind. The controls that edit the Rust relation's action or outcome
//!   map have no form here; the README lists them.

mod common;

use common::{bind, compile, mutant, mutant_in, source};
use umpire_native::{Interpreter, RefinementCheck};

/// The Rust checks' bound.
const BUDGET: usize = 4096;

/// `source` as `protocol.py`, explored on `world` within `budget` and checked against
/// `Activity`, with the number of rejected stale `Matching.poll` edges.
fn refine(source: &str, world: &str, budget: usize) -> (RefinementCheck, usize) {
    let compiled = compile("protocol", source);
    let refinement = compiled.refinement().unwrap_or_else(|| panic!("protocol: no refines="));
    let target = refinement.target().document().model.as_ref().unwrap_or_else(|| panic!("target"));
    let relation =
        refinement.document().refinement.as_ref().unwrap_or_else(|| panic!("no relation"));
    let model = compiled.document().model.as_ref().unwrap_or_else(|| panic!("no Model"));
    let interpreter = Interpreter::new(model, &bind(model, world))
        .unwrap_or_else(|error| panic!("{world}: run error: {error:?}"));
    let exploration =
        interpreter.explore(budget).unwrap_or_else(|error| panic!("{world}: {error:?}"));
    let stale = exploration
        .transitions()
        .iter()
        .filter(|edge| {
            let entry = interpreter.render_entry(&interpreter.catalog()[edge.entry]);
            entry.starts_with("Matching.poll(")
                && interpreter.render_outcome(edge.emitted.outcome) == "FAILED_PRECONDITION"
        })
        .count();
    let check = exploration
        .refine(target, relation)
        .unwrap_or_else(|error| panic!("{world}: refinement: {error:?}"));
    (check, stale)
}

/// The twelve selected Worlds with their pinned edges and stutters.
const SELECTED: [(&str, usize, usize); 12] = [
    ("1/1,1,none,none", 22, 0),
    ("3/1,1,none,none", 282, 30),
    ("3/none,none,none,none", 159, 18),
    ("2/1,1,none,none", 116, 9),
    ("1/none,none,3,none", 53, 0),
    ("3/none,none,none,2", 459, 50),
    ("3/3,3,3,3", 1350, 150),
    ("2/1,1,1,1", 78, 6),
    ("2/none,2,none,2", 261, 21),
    ("3/3,1,3,none", 818, 94),
    ("2/none,3,3,2", 552, 45),
    ("3/2,none,none,none", 210, 24),
];

#[test]
fn every_selected_world_refines_activity() {
    let healthy = source("protocol");
    for (world, edges, stutters) in SELECTED {
        let (check, stale) = refine(&healthy, world, BUDGET);
        let line = format!("refinement Activity: holds ({edges} edges, {stutters} stutters)");
        assert_eq!(check.to_string(), line, "{world}");
        assert_eq!(stale, stutters, "{world}: the stutters are the rejected stale polls");
    }
}

/// A budget that cuts the exploration leaves the verdict incomplete.
#[test]
fn a_cut_exploration_holds_incomplete() {
    let (check, _) = refine(&source("protocol"), ALL_TIMERS, 4);
    assert_eq!(check.to_string(), "refinement Activity: holds (incomplete: budget)");
}

const ALL_TIMERS: &str = "3/3,3,3,3";
const SPANNING: &str = "3/3,1,3,none";

/// Each control: its name, World, edited source, and the action and kind of the failure the
/// check reports, its first failing edge in canonical order.
#[test]
#[expect(clippy::too_many_lines, reason = "one independently specified protocol edit per control")]
fn every_control_is_refuted_with_its_kind() {
    let healthy = source("protocol");
    let controls: [(&str, &str, String, &str, &str); 10] = [
        (
            "erased heartbeat budget",
            ALL_TIMERS,
            mutant(
                &healthy,
                "heartbeat_remaining=self.heartbeat_budget,",
                "heartbeat_remaining=countdown.arm(None),",
            ),
            "Matching.poll",
            "no-abstract-step",
        ),
        (
            "defaulted spanning budget",
            ALL_TIMERS,
            mutant(
                &healthy,
                "schedule_to_close_remaining=self.execution_budget,",
                "schedule_to_close_remaining=3\n            if self.execution_budget is None\n            else self.execution_budget,",
            ),
            "Caller.request_cancel",
            "no-abstract-step",
        ),
        (
            "countdown skips heartbeat",
            ALL_TIMERS,
            mutant(
                &healthy,
                "        self.heartbeat_budget = countdown.tick(self.heartbeat_budget)\n",
                "",
            ),
            "Deadline.tick",
            "no-abstract-step",
        ),
        (
            "heartbeat does not reset",
            ALL_TIMERS,
            mutant_in(
                &healthy,
                "def record_heartbeat(",
                "def respond_canceled(",
                "        self.heartbeat_budget = countdown.arm(World.heartbeat_timeout)\n",
                "",
            ),
            "Worker.record_heartbeat",
            "no-abstract-step",
        ),
        (
            "retry replenishes spanning budget",
            SPANNING,
            mutant_in(
                &healthy,
                "def retry(",
                "def close(",
                "        self.attempt += 1\n",
                "        self.attempt += 1\n        self.execution_budget = countdown.arm(World.schedule_to_close)\n",
            ),
            "Worker.respond_failed",
            "no-abstract-step",
        ),
        (
            "local expiry outranks spanning expiry",
            ALL_TIMERS,
            mutant(
                &healthy,
                "        if countdown.expired(self.execution_budget):\n",
                "        if countdown.expired(self.attempt_budget):\n            self.retained_failure = Failure.START_TO_CLOSE\n            self.attempt_expired()\n        elif countdown.expired(self.execution_budget):\n",
            ),
            "Deadline.tick",
            "no-abstract-step",
        ),
        (
            "retry outranks spanning expiry",
            ALL_TIMERS,
            mutant(
                &healthy,
                "        if countdown.expired(self.execution_budget):\n",
                "        if (\n            countdown.expired(self.attempt_budget)\n            and not self.cancellation_pending\n            and self.attempt < World.maximum_attempts\n        ):\n            self.retained_failure = Failure.START_TO_CLOSE\n            self.retry()\n        elif countdown.expired(self.execution_budget):\n",
            ),
            "Deadline.tick",
            "no-abstract-step",
        ),
        (
            "cancellation acknowledgement completes",
            ALL_TIMERS,
            mutant_in(
                &healthy,
                "def respond_canceled(",
                "def tick(",
                "self.close(Terminal.CANCELED)",
                "self.close(Terminal.COMPLETED)",
            ),
            "Worker.respond_canceled",
            "no-abstract-step",
        ),
        (
            "rejection becomes acceptance",
            ALL_TIMERS,
            mutant_in(
                &healthy,
                "def respond_completed(",
                "def respond_failed(",
                "        if attempt != self.attempt:\n            raise Rejection.NOT_FOUND\n\n        self.close(Terminal.COMPLETED)\n",
                "        if attempt != self.attempt and self.closed:\n            raise Rejection.NOT_FOUND\n\n        if attempt == self.attempt:\n            self.close(Terminal.COMPLETED)\n",
            ),
            "Worker.respond_completed",
            "outcome-differs",
        ),
        (
            "start at attempt two",
            ALL_TIMERS,
            mutant(
                &healthy,
                "attempt: int = between(1, MAX_ATTEMPTS, starts=1)",
                "attempt: int = between(1, MAX_ATTEMPTS, starts=2)",
            ),
            "start",
            "start-not-allowed",
        ),
    ];
    for (name, world, source, action, kind) in controls {
        let (check, _) = refine(&source, world, BUDGET);
        let line = format!("refinement Activity: refuted ({action}): {kind}");
        assert_eq!(check.to_string(), line, "{name}");
    }
}

/// A control whose text a later edit of `protocol.py` removed fails rather than equal the
/// healthy source.
#[test]
#[should_panic(expected = "the mutated text occurs 0 times, not once")]
fn a_control_whose_text_no_longer_occurs_fails() {
    mutant(&source("protocol"), "heartbeat_remaining=None,", "");
}
