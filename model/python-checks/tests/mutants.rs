//! Seeded source mutants of the protocol Model (fn-283.6, fn-332.1): the twenty protocol
//! source-only mutants of `../shared/protocol/activity/mutants.rs`, each one exact edit of
//! `protocol.py` ([`common::mutant_in`]) that leaves every `@invariant` and progress claim as
//! written.
//!
//! On the Rust harness's World, each mutant's reached graph differs from the healthy one (some
//! edge, its facts included, is added or lost), and the claims it refutes are pinned. Every
//! mutant but `wrong-expiry-fact` refutes at least one law; no claim reads a fact, so a scenario
//! catches that one.

mod common;

use std::collections::BTreeSet;
use std::ffi::OsString;
use std::fs;
use std::path::Path;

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

/// `wrong-expiry-fact` refutes no law, since no claim reads a fact; a scenario catches it. On the
/// project's default World, the pending `StartToClose` expiry's `emits` fails on the mutant and
/// passes on the healthy protocol.
#[test]
fn a_scenario_fails_on_the_wrong_expiry_fact() {
    let healthy = source("protocol");
    let (_, mutated) = mutants(&healthy)
        .into_iter()
        .find(|(name, _)| name == "wrong-expiry-fact")
        .unwrap_or_else(|| panic!("no wrong-expiry-fact"));
    let (status, healthy) = scenarios(&healthy);
    assert_eq!(status, 0, "{healthy}");
    let (status, report) = scenarios(&mutated);
    assert_eq!(status, 1, "{report}");
    let failed: Vec<&str> = report.lines().filter(|line| line.contains(": failed")).collect();
    assert_eq!(failed.len(), 1, "{report}");
    assert!(
        failed[0].contains("tests_protocol.py::a_pending_start_to_close_expiry_times_out: failed"),
        "{report}"
    );
}

/// `umpire test` on a copy of the project whose `protocol.py` is `source`, run in-process on
/// the protocol's scenarios: the exit status and the report.
fn scenarios(source: &str) -> (u8, String) {
    let root = common::project_root();
    let copy =
        Path::new(env!("CARGO_TARGET_TMPDIR")).join(format!("python-{:016x}", fxhash(source)));
    fs::create_dir_all(copy.join("lib")).unwrap_or_else(|error| panic!("{error}"));
    for file in ["pyproject.toml", "activity.py", "tests_protocol.py"] {
        fs::copy(root.join(file), copy.join(file))
            .unwrap_or_else(|error| panic!("{file}: {error}"));
    }
    for entry in fs::read_dir(root.join("lib")).unwrap_or_else(|error| panic!("{error}")) {
        let path = entry.unwrap_or_else(|error| panic!("{error}")).path();
        if path.extension().is_some_and(|extension| extension == "py") {
            let name = path.file_name().unwrap_or_else(|| panic!("{}", path.display()));
            fs::copy(&path, copy.join("lib").join(name)).unwrap_or_else(|error| panic!("{error}"));
        }
    }
    fs::write(copy.join("protocol.py"), source).unwrap_or_else(|error| panic!("{error}"));
    let file = copy.join("tests_protocol.py");
    let args = [OsString::from("test"), file.into_os_string()];
    let (mut stdout, mut stderr) = (Vec::new(), Vec::new());
    let status = umpire_cli::run(args, &mut stdout, &mut stderr);
    let report =
        format!("{}{}", String::from_utf8_lossy(&stdout), String::from_utf8_lossy(&stderr));
    (status, report)
}

/// A stable name for one source's copy.
fn fxhash(text: &str) -> u64 {
    text.bytes().fold(0xcbf2_9ce4_8422_2325, |hash, byte| {
        (hash ^ u64::from(byte)).wrapping_mul(0x0100_0000_01b3)
    })
}

/// A mutant whose text a later edit of `protocol.py` removed fails rather than equal the
/// healthy source.
#[test]
#[should_panic(expected = "the mutated text occurs 0 times, not once")]
fn a_mutant_whose_text_no_longer_occurs_fails() {
    mutant(&source("protocol"), "no such line\n", "");
}
