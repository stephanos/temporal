//! The Python Models of `model/python` on their selected Worlds: the v1 interpreter and TLC
//! agree, as the framework's P1 gate checks the Kettle (`umpire-cli` `tests/main/gate.rs`).
//!
//! - Each case lowers its Model with the project's `lib/` imports, passes `validate()`, and the
//!   interpreter reaches the pinned states and edges with every claim holding.
//! - The edges include the stale `NOT_FOUND` answers of the owner's 2026-12-10 decision
//!   (`respond_completed` or `respond_failed` naming another attempt). Without them each graph
//!   has the Rust Model's edge count, which the case pins too.
//! - With `UMPIRE_BACKENDS=require` (nextest's `jvm` group; outside nextest
//!   `UMPIRE_TLC_UNGROUPED=1`), TLC checks the emitted module too: the same class, the same
//!   reached states and the same verdict per claim. Each such case writes TLC's output and the
//!   comparison to `model/python/.umpire/evidence/agreement/<case>.txt`.
//!
//! A World is written `maximum_attempts/schedule_to_start,start_to_close,schedule_to_close,
//! heartbeat_timeout` ([`WORLD_FIELDS`]), with `none` for an absent timeout.

use std::collections::BTreeMap;
use std::fs;
use std::path::{Path, PathBuf};

use umpire_compare::{Class, Tlc, TlcOutcome, Verdict, check};
use umpire_frontend::{ModulePath, Project};
use umpire_ir::{self as ir, SourceFile, WorldBinding, model_hash, validate};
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

#[test]
fn activity_default() {
    agree(&ACTIVITY, "3/1,1,none,none", 21, 150, 96);
}

#[test]
fn activity_all_three() {
    agree(&ACTIVITY, "3/3,3,3,3", 87, 1197, 747);
}

#[test]
fn activity_short_attempt_under_global() {
    agree(&ACTIVITY, "3/3,1,3,none", 45, 504, 306);
}

#[test]
fn activity_heartbeat_only() {
    agree(&ACTIVITY, "3/none,none,none,2", 27, 246, 156);
}

#[test]
fn protocol_default() {
    agree(&PROTOCOL, "2/1,1,none,none", 23, 107, 80);
}

#[test]
fn protocol_all_three() {
    agree(&PROTOCOL, "3/3,3,3,3", 90, 1200, 750);
}

#[test]
fn protocol_no_waiting_deadline() {
    agree(&PROTOCOL, "2/none,3,3,2", 59, 507, 372);
}

#[test]
fn protocol_short_attempt_under_global() {
    agree(&PROTOCOL, "3/3,1,3,none", 69, 724, 442);
}

/// The World fields in the order a World string gives them, bound by name.
const WORLD_FIELDS: [&str; 5] = [
    "maximum_attempts",
    "schedule_to_start",
    "start_to_close",
    "schedule_to_close",
    "heartbeat_timeout",
];

/// A Model file of the project and the names of its claims, every one expected to hold.
struct Model {
    module: &'static str,
    claims: &'static [&'static str],
}

/// Checks `model` on `world`: the pinned counts and verdicts, and TLC's agreement when required.
/// `rust_edges` is the edge count without the stale answers.
fn agree(model: &Model, world: &str, states: usize, edges: usize, rust_edges: usize) {
    let label = format!("{} {world}", model.module);
    let lowered = lower(model.module);
    let binding = bind(&lowered, world);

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
                || entry.starts_with("Worker.respond_failed(");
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
    let file = directory.join(format!("{}-{}.txt", model.module, world.replace(['/', ','], "_")));
    let evidence = format!("{label} ({hash})\n{}==== comparison ====\n{summary}", checked.evidence);
    fs::write(&file, evidence).unwrap_or_else(|error| panic!("{}: {error}", file.display()));
    let tlc = &checked.run;
    assert_eq!(tlc.class, Class::Complete, "{label}: TLC {}\n{summary}", tlc.detail);
    assert!(checked.agreement.agrees(), "{label}: {:?}\n{summary}", checked.agreement);
    assert_eq!(tlc.states, run.states, "{label}: reached states\n{summary}");
    assert_eq!(tlc.verdicts, expected, "{label}: TLC verdicts\n{summary}");
}

/// The Model of `module`, lowered with the project modules it imports and validated.
fn lower(module: &str) -> ir::Model {
    let root = project_root();
    let path = root.join(format!("{module}.py"));
    let source =
        fs::read_to_string(&path).unwrap_or_else(|error| panic!("{}: {error}", path.display()));
    let file = SourceFile { id: 1, path: format!("{module}.py"), sha256: vec![0; 32] };
    let compiled = Project::new(&root)
        .compile_source(&source, &file, &ModulePath::module(module))
        .into_result()
        .unwrap_or_else(|diagnostics| panic!("{module}: refused: {diagnostics:#?}"));
    let document = compiled.into_document();
    validate(&document).unwrap_or_else(|error| panic!("{module}: validate() refuses: {error:?}"));
    document.model.unwrap_or_else(|| panic!("{module}: no Model"))
}

/// The binding of `world` to the Model's World fields, matched by name to [`WORLD_FIELDS`].
fn bind(model: &ir::Model, world: &str) -> WorldBinding {
    let (attempts, timeouts) = world.split_once('/').unwrap_or_else(|| panic!("World {world}"));
    let texts: Vec<&str> = std::iter::once(attempts).chain(timeouts.split(',')).collect();
    assert_eq!(texts.len(), WORLD_FIELDS.len(), "World {world}");
    let given: BTreeMap<&str, &str> = WORLD_FIELDS.into_iter().zip(texts).collect();
    let fields = &model.world.as_ref().unwrap_or_else(|| panic!("no World")).fields;
    assert_eq!(fields.len(), given.len(), "World {world}: the Model's World fields");
    let values = fields
        .iter()
        .map(|field| {
            let text = given
                .get(field.name.as_str())
                .unwrap_or_else(|| panic!("World {world}: no value for `{}`", field.name));
            let optional = matches!(
                field.value_type.as_ref().and_then(|ty| ty.kind.as_ref()),
                Some(ir::r#type::Kind::OptionType(_))
            );
            ir::Binding { id: field.id, value: Some(value(text, optional)) }
        })
        .collect();
    WorldBinding { values }
}

/// `none`, or an integer, wrapped in `some` for an optional field.
fn value(text: &str, optional: bool) -> ir::Value {
    use ir::option_value::Kind as O;
    use ir::value::Kind as V;
    let wrap = |kind| ir::Value { kind: Some(kind) };
    if text == "none" {
        return wrap(V::Option(Box::new(ir::OptionValue {
            kind: Some(O::None(ir::NoneValue {})),
        })));
    }
    let int = wrap(V::IntValue(text.parse().unwrap_or_else(|_| panic!("not a value: {text}"))));
    if optional {
        wrap(V::Option(Box::new(ir::OptionValue { kind: Some(O::Some(Box::new(int))) })))
    } else {
        int
    }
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

fn project_root() -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR")).join("../python")
}

fn framework_root() -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR")).join("../../../umpire")
}
