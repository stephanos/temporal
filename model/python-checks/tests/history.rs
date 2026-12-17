//! A recorded Workflow Event History judged against the unchanged `Activity` Model, through
//! `python/activity_history.py` and the flattener of `src/history.rs`.
//!
//! The fixture `testdata/history/two-activities.json` holds two activities under
//! `MaximumAttempts: 2`: A (event 5) completes and B (event 11) fails non-retryably, both at
//! attempt 1. The seeds edit its parsed JSON, and an edit of a member that is not there fails.

mod common;

use std::ffi::OsString;
use std::fs;
use std::path::{Path, PathBuf};

use serde_json::{Value, json};
use temporal_python_checks::history::{Flattened, Group, Refusal, flatten};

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

const SCHEDULED: &str = "/activityTaskScheduledEventAttributes";

/// The fixture with `edit` applied to its parsed JSON, as text.
fn edited(edit: impl FnOnce(&mut Value)) -> String {
    let mut history: Value =
        serde_json::from_str(&fixture()).unwrap_or_else(|error| panic!("fixture: {error}"));
    edit(&mut history);
    history.to_string()
}

/// The event `id` of `history`.
fn event(history: &mut Value, id: u64) -> &mut Value {
    let wanted = json!(id.to_string());
    history["events"]
        .as_array_mut()
        .and_then(|events| events.iter_mut().find(|event| event["eventId"] == wanted))
        .unwrap_or_else(|| panic!("no event {id}"))
}

/// Sets the member of `event` at the JSON pointer `at`, which must exist.
fn set(event: &mut Value, at: &str, value: Value) {
    *event.pointer_mut(at).unwrap_or_else(|| panic!("no member {at}")) = value;
}

/// Removes the member `name` of the object at `at`, which must be there.
fn remove(event: &mut Value, at: &str, name: &str) {
    let object = event.pointer_mut(at).and_then(Value::as_object_mut);
    let removed = object.and_then(|object| object.remove(name));
    assert!(removed.is_some(), "no member {name} at {at:?}");
}

fn flat(text: &str) -> Flattened {
    flatten(text).unwrap_or_else(|refusal| panic!("{refusal}"))
}

fn refusal(text: &str) -> Refusal {
    flatten(text).err().unwrap_or_else(|| panic!("not refused"))
}

#[test]
fn a_retryable_failure_that_closes_is_unexplained() {
    // With attempt 1 below the maximum of 2, a retryable failure retries, so a server that
    // closes the activity skipped the retry.
    let text = edited(|history| {
        let failed = event(history, B_FAILED);
        set(
            failed,
            "/activityTaskFailedEventAttributes/failure/applicationFailureInfo/nonRetryable",
            json!(false),
        );
    });
    let (status, report, findings) = judge("retryable", &only_group(flat(&text)));
    assert_eq!(status, 1, "{report}");
    assert_eq!(findings, [("ActivityHistory.failed".to_owned(), B_FAILED)], "{report}");
    assert!(report.contains("finding=unexplained"), "{report}");
}

#[test]
fn a_listed_error_type_is_not_retryable() {
    // The failure type in the policy's `nonRetryableErrorTypes` ends the activity even when the
    // failure itself is not marked.
    let text = edited(|history| {
        let scheduled = event(history, 11);
        let policy = scheduled.pointer_mut("/activityTaskScheduledEventAttributes/retryPolicy");
        let policy = policy.and_then(Value::as_object_mut).unwrap_or_else(|| panic!("no policy"));
        policy.insert("nonRetryableErrorTypes".to_owned(), json!(["BFailure"]));
        let failed = event(history, B_FAILED);
        set(
            failed,
            "/activityTaskFailedEventAttributes/failure/applicationFailureInfo/nonRetryable",
            json!(false),
        );
    });
    let (status, report, findings) = judge("listed", &only_group(flat(&text)));
    assert_eq!((status, findings.len()), (0, 0), "{report}");
}

#[test]
fn a_close_after_a_close_is_unexplained() {
    // B's Failed event becomes a second Completed event of A, which has completed already.
    let text = edited(|history| {
        let failed = event(history, B_FAILED);
        set(failed, "/eventType", json!("EVENT_TYPE_ACTIVITY_TASK_COMPLETED"));
        let attributes =
            failed.as_object_mut().and_then(|e| e.remove("activityTaskFailedEventAttributes"));
        let mut attributes = attributes.unwrap_or_else(|| panic!("no Failed attributes"));
        attributes["scheduledEventId"] = json!("5");
        attributes["startedEventId"] = json!("6");
        failed["activityTaskCompletedEventAttributes"] = attributes;
    });
    let (status, report, findings) = judge("close-after-close", &only_group(flat(&text)));
    assert_eq!(status, 1, "{report}");
    assert_eq!(findings, [("ActivityHistory.completed".to_owned(), B_FAILED)], "{report}");
    assert!(report.contains("finding=unexplained"), "{report}");
}

#[test]
fn activities_with_different_policies_are_judged_in_their_own_worlds() {
    let text = edited(|history| {
        set(event(history, 11), &format!("{SCHEDULED}/retryPolicy/maximumAttempts"), json!(3));
    });
    let flattened = flat(&text);
    let worlds: Vec<(u64, usize)> =
        flattened.groups.iter().map(|group| (group.maximum_attempts, group.lines.len())).collect();
    assert_eq!(worlds, [(2, 3), (3, 3)]);
    for group in &flattened.groups {
        let (status, report, _) = judge("worlds", group);
        assert_eq!(status, 0, "{report}");
        assert!(report.contains("runs=1 findings=0"), "{report}");
    }
}

#[test]
fn the_flattener_refuses_what_the_model_cannot_judge() {
    let cases: [(&str, Option<u64>, &str, fn(&mut Value)); 17] = [
        ("a non-increasing eventId", Some(5), "does not increase past 6", |h| {
            set(event(h, 7), "/eventId", json!("5"));
        }),
        (
            "an undeclared eventType",
            Some(7),
            "undeclared eventType EVENT_TYPE_TIMER_STARTED",
            |h| {
                set(event(h, 7), "/eventType", json!("EVENT_TYPE_TIMER_STARTED"));
            },
        ),
        ("the short eventType form", Some(7), "undeclared eventType ActivityTaskCompleted", |h| {
            set(event(h, 7), "/eventType", json!("ActivityTaskCompleted"));
        }),
        ("a timeout", Some(13), "ACTIVITY_TASK_TIMED_OUT is out of scope", |h| {
            set(event(h, 13), "/eventType", json!("EVENT_TYPE_ACTIVITY_TASK_TIMED_OUT"));
        }),
        ("a cancel request", Some(13), "ACTIVITY_TASK_CANCEL_REQUESTED is out of scope", |h| {
            set(event(h, 13), "/eventType", json!("EVENT_TYPE_ACTIVITY_TASK_CANCEL_REQUESTED"));
        }),
        ("a cancellation", Some(13), "ACTIVITY_TASK_CANCELED is out of scope", |h| {
            set(event(h, 13), "/eventType", json!("EVENT_TYPE_ACTIVITY_TASK_CANCELED"));
        }),
        (
            "a dangling scheduledEventId",
            Some(13),
            "`scheduledEventId` 9 names no earlier event",
            |h| {
                set(
                    event(h, 13),
                    "/activityTaskFailedEventAttributes/scheduledEventId",
                    json!("9"),
                );
            },
        ),
        (
            "a dangling startedEventId",
            Some(13),
            "`startedEventId` 99 names no earlier event",
            |h| {
                set(event(h, 13), "/activityTaskFailedEventAttributes/startedEventId", json!("99"));
            },
        ),
        (
            "another activity's Started event",
            Some(13),
            "`startedEventId` 6 belongs to the activity scheduled at 5, not 11",
            |h| {
                set(event(h, 13), "/activityTaskFailedEventAttributes/startedEventId", json!("6"));
            },
        ),
        ("a compacted retry", Some(6), "Started `attempt` 2", |h| {
            set(event(h, 6), "/activityTaskStartedEventAttributes/attempt", json!(2));
        }),
        ("an unbounded retry policy", Some(5), "outside 1..=3", |h| {
            set(event(h, 5), &format!("{SCHEDULED}/retryPolicy/maximumAttempts"), json!(0));
        }),
        (
            "a schedule-to-close bound",
            Some(5),
            "`scheduleToCloseTimeout` 30s is out of scope",
            |h| {
                set(event(h, 5), &format!("{SCHEDULED}/scheduleToCloseTimeout"), json!("30s"));
            },
        ),
        (
            "a Failed without application failure info",
            Some(13),
            "no `failure.applicationFailureInfo`",
            |h| {
                remove(
                    event(h, 13),
                    "/activityTaskFailedEventAttributes/failure",
                    "applicationFailureInfo",
                );
            },
        ),
        ("a missing eventId", None, "event 7 has no integer `eventId`", |h| {
            remove(event(h, 7), "", "eventId");
        }),
        ("a missing eventType", Some(7), "no `eventType`", |h| {
            remove(event(h, 7), "", "eventType");
        }),
        ("missing attributes", Some(7), "no `activityTaskCompletedEventAttributes`", |h| {
            remove(event(h, 7), "", "activityTaskCompletedEventAttributes");
        }),
        ("no events array", None, "no `events` array", |h| {
            *h = json!({});
        }),
    ];
    for (name, event_id, reason, edit) in cases {
        let refusal = refusal(&edited(edit));
        assert_eq!(refusal.event_id, event_id, "{name}: {refusal}");
        assert!(refusal.to_string().contains(reason), "{name}: {refusal}");
    }
    assert!(flatten("{").is_err_and(|refusal| refusal.event_id.is_none()));
}

#[test]
fn a_seed_that_edits_a_missing_member_fails() {
    let result = std::panic::catch_unwind(|| {
        edited(|history| set(event(history, 7), "/no/such/member", json!(1)))
    });
    assert!(result.is_err(), "an edit of a missing member must fail the test");
    let result = std::panic::catch_unwind(|| {
        edited(|history| {
            event(history, 99);
        })
    });
    assert!(result.is_err(), "an edit of a missing event must fail the test");
}
