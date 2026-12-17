//! A recorded Workflow Event History judged against the unchanged `Activity` Model, through
//! `python/activity_history.py` and the flattener of `src/history.rs`.
//!
//! The fixture `testdata/history/two-activities.json` holds two activities under
//! `MaximumAttempts: 2`: A (event 5) completes and B (event 11) fails non-retryably, both at
//! attempt 1. The seeds are exact edits of its text, each of which must occur once.

mod common;

use std::ffi::OsString;
use std::fs;
use std::path::{Path, PathBuf};

use temporal_python_checks::history::{Flattened, Group, flatten};

const B_SCHEDULED: u64 = 11;
const B_FAILED: u64 = 13;

fn fixture() -> String {
    let path = Path::new(env!("CARGO_MANIFEST_DIR")).join("testdata/history/two-activities.json");
    fs::read_to_string(&path).unwrap_or_else(|error| panic!("{}: {error}", path.display()))
}

/// `umpire judge --log` in-process on `group`: the exit status, the report, and the
/// `(rule, History eventId)` of each finding.
fn judge(label: &str, group: &Group) -> (u8, String, Vec<(String, u64)>) {
    let file: PathBuf = Path::new(env!("CARGO_TARGET_TMPDIR")).join(format!(
        "history-{}-{label}-{}.jsonl",
        std::process::id(),
        group.maximum_attempts
    ));
    fs::write(&file, group.jsonl()).unwrap_or_else(|error| panic!("{}: {error}", file.display()));
    let mut args: Vec<OsString> =
        vec!["judge".into(), "--log".into(), file.clone().into_os_string()];
    let world = [
        ("maximum_attempts", group.maximum_attempts.to_string()),
        ("schedule_to_start", "none".to_owned()),
        ("start_to_close", "none".to_owned()),
        ("schedule_to_close", "none".to_owned()),
        ("heartbeat_timeout", "none".to_owned()),
    ];
    for (field, value) in world {
        args.push("--world".into());
        args.push(format!("{field}={value}").into());
    }
    args.push(common::project_root().join("activity_history.py").into_os_string());
    let (mut stdout, mut stderr) = (Vec::new(), Vec::new());
    let status = umpire_cli::run(args, &mut stdout, &mut stderr);
    let report =
        format!("{}{}", String::from_utf8_lossy(&stdout), String::from_utf8_lossy(&stderr));
    let findings = report
        .lines()
        .filter(|line| line.contains(" finding=") && !line.contains("finding=none"))
        .map(|line| {
            let field = |name: &str| {
                let start = line.find(name).unwrap_or_else(|| panic!("no {name} in {line}"));
                line[start + name.len()..].split([' ']).next().unwrap_or_default().to_owned()
            };
            let number = field(" line=").parse().unwrap_or_else(|_| panic!("line in {line}"));
            let event_id = group.event_id(number).unwrap_or_else(|| panic!("line {number}"));
            (field(" at="), event_id)
        })
        .collect();
    let _ = fs::remove_file(&file);
    (status, report, findings)
}

fn only_group(flattened: Flattened) -> Group {
    assert_eq!(flattened.groups.len(), 1, "one World");
    flattened.groups.into_iter().next().unwrap_or_else(|| panic!("no group"))
}

#[test]
fn healthy_history_is_accepted() {
    let flattened = flatten(&fixture()).unwrap_or_else(|refusal| panic!("{refusal}"));
    // Seventeen events, less the six of the two activities: the workflow's own start and
    // completion and its three workflow tasks.
    assert_eq!(flattened.ignored, 11);
    let group = only_group(flattened);
    assert_eq!(group.maximum_attempts, 2);
    assert_eq!(group.event_ids.len(), 6, "scheduled, started and a close for each activity");

    let (status, report, findings) = judge("healthy", &group);
    assert_eq!(status, 0, "{report}");
    assert!(findings.is_empty(), "{report}");
    assert_eq!(
        report.matches("finding=none accepted=2 rejected=0 disabled=0 reads=0 events=2").count(),
        2,
        "{report}"
    );
    assert!(report.contains("runs=2 findings=0"), "{report}");
}

/// The fixture with `original`, which must occur once, replaced.
fn seeded(original: &str, replacement: &str) -> String {
    common::mutant(&fixture(), original, replacement)
}

#[test]
fn a_retryable_failure_that_closes_is_unexplained() {
    // With attempt 1 below the maximum of 2, a retryable failure retries, so a server that
    // closes the activity skipped the retry.
    let text = seeded("\"nonRetryable\": true", "\"nonRetryable\": false");
    let group = only_group(flatten(&text).unwrap_or_else(|refusal| panic!("{refusal}")));
    let (status, report, findings) = judge("retryable", &group);
    assert_eq!(status, 1, "{report}");
    assert_eq!(findings, [("ActivityHistory.failed".to_owned(), B_FAILED)], "{report}");
    assert!(report.contains("finding=unexplained"), "{report}");
}

#[test]
fn a_close_after_a_close_is_unexplained() {
    // B's Failed event becomes a second Completed event of A, which has completed already.
    // Retargeting A's own Completed event at B would name a Scheduled event that comes later,
    // which the flattener refuses as dangling before the Model sees it.
    let mut text = fixture();
    for (original, replacement) in [
        ("EVENT_TYPE_ACTIVITY_TASK_FAILED", "EVENT_TYPE_ACTIVITY_TASK_COMPLETED"),
        ("activityTaskFailedEventAttributes", "activityTaskCompletedEventAttributes"),
        (
            "\"scheduledEventId\": \"11\",\n        \"startedEventId\": \"12\"",
            "\"scheduledEventId\": \"5\",\n        \"startedEventId\": \"6\"",
        ),
    ] {
        text = common::mutant(&text, original, replacement);
    }
    let group = only_group(flatten(&text).unwrap_or_else(|refusal| panic!("{refusal}")));
    let (status, report, findings) = judge("close-after-close", &group);
    assert_eq!(status, 1, "{report}");
    assert_eq!(findings, [("ActivityHistory.completed".to_owned(), B_FAILED)], "{report}");
    assert!(report.contains("finding=unexplained"), "{report}");
}

#[test]
fn the_flattener_refuses_what_the_model_cannot_judge() {
    let event_id = |id: u64| format!("\"eventId\": \"{id}\"");
    let cases = [
        (
            "an eventId that does not increase",
            event_id(7),
            event_id(5),
            5,
            "does not increase past 6",
        ),
        (
            "an undeclared eventType",
            "EVENT_TYPE_ACTIVITY_TASK_COMPLETED".to_owned(),
            "EVENT_TYPE_TIMER_STARTED".to_owned(),
            7,
            "undeclared eventType EVENT_TYPE_TIMER_STARTED",
        ),
        (
            "an out-of-scope timeout",
            "EVENT_TYPE_ACTIVITY_TASK_FAILED".to_owned(),
            "EVENT_TYPE_ACTIVITY_TASK_TIMED_OUT".to_owned(),
            13,
            "ACTIVITY_TASK_TIMED_OUT is out of scope",
        ),
        (
            "a dangling scheduledEventId",
            format!("\"scheduledEventId\": \"{B_SCHEDULED}\",\n        \"startedEventId\": \"12\""),
            "\"scheduledEventId\": \"9\",\n        \"startedEventId\": \"12\"".to_owned(),
            13,
            "`scheduledEventId` 9 names no earlier event",
        ),
        (
            "a dangling startedEventId",
            "\"startedEventId\": \"12\"".to_owned(),
            "\"startedEventId\": \"99\"".to_owned(),
            13,
            "`startedEventId` 99 names no earlier event",
        ),
        (
            "a compacted retry",
            "\"attempt\": 1,\n        \"workerVersion\": {\n          \"buildId\"".to_owned(),
            "\"attempt\": 2,\n        \"workerVersion\": {\n          \"buildId\"".to_owned(),
            6,
            "Started `attempt` 2",
        ),
        (
            "an unbounded retry policy",
            "\"maximumAttempts\": 2".to_owned(),
            "\"maximumAttempts\": 0".to_owned(),
            5,
            "outside 1..=3",
        ),
    ];
    for (name, original, replacement, event_id, reason) in cases {
        // A case's text may occur in several events; the first occurrence is the one it names.
        let source = fixture();
        let at =
            source.find(&original).unwrap_or_else(|| panic!("{name}: {original:?} does not occur"));
        let text = format!("{}{}{}", &source[..at], replacement, &source[at + original.len()..]);
        let refusal = flatten(&text).err().unwrap_or_else(|| panic!("{name}: not refused"));
        assert_eq!(refusal.event_id, Some(event_id), "{name}: {refusal}");
        assert!(refusal.to_string().contains(reason), "{name}: {refusal}");
    }
    assert!(flatten("{").is_err_and(|refusal| refusal.event_id.is_none()));
}

#[test]
fn a_seed_whose_text_is_missing_fails() {
    let result = std::panic::catch_unwind(|| seeded("no such text", "x"));
    assert!(result.is_err(), "a missing anchor must fail the test");
}
