//! Flattens a protojson Workflow Event History into the JSON Lines that
//! `umpire judge --log` reads for `python/activity_history.py`.
//!
//! A History is one document whose events carry transitions, and `--log` reads one object per
//! line, each naming its entity and the state it asserts. This turns the first into the second
//! and refuses, naming the `eventId`, whatever the Activity Model cannot judge yet. It judges
//! nothing and is no part of the framework. Field map and limits:
//! `testdata/history/README.md`.

use std::collections::BTreeMap;
use std::fmt;

use serde_json::{Map, Value, json};

/// The ceiling of the Model World's `maximum_attempts` (`MAX_ATTEMPTS` in `activity.py`).
const MAX_ATTEMPTS: u64 = 3;

/// `eventType` prefixes of the workflow-level events that carry no Activity evidence.
const IGNORED: [&str; 2] = ["EVENT_TYPE_WORKFLOW_EXECUTION_", "EVENT_TYPE_WORKFLOW_TASK_"];

/// Activity events the Model cannot judge yet, each refused by name.
const OUT_OF_SCOPE: [&str; 3] = [
    "EVENT_TYPE_ACTIVITY_TASK_TIMED_OUT",
    "EVENT_TYPE_ACTIVITY_TASK_CANCEL_REQUESTED",
    "EVENT_TYPE_ACTIVITY_TASK_CANCELED",
];

/// A History the flattener refuses, at `event_id` when one is known.
#[derive(Debug, PartialEq, Eq)]
pub struct Refusal {
    pub event_id: Option<u64>,
    pub reason: String,
}

impl fmt::Display for Refusal {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self.event_id {
            Some(id) => write!(f, "eventId {id}: {}", self.reason),
            None => f.write_str(&self.reason),
        }
    }
}

/// The activities of one World, flattened in `eventId` order.
#[derive(Debug)]
pub struct Group {
    /// The World's `maximum_attempts`; every timeout is `none`, since time is not judged.
    pub maximum_attempts: u64,
    /// One JSON object per line.
    pub lines: Vec<String>,
    /// The History `eventId` each line came from.
    pub event_ids: Vec<u64>,
}

impl Group {
    /// The JSON Lines text, one object per line.
    pub fn jsonl(&self) -> String {
        self.lines.iter().map(|line| format!("{line}\n")).collect()
    }

    /// The History `eventId` of the 1-based `line` of [`Group::jsonl`].
    pub fn event_id(&self, line: usize) -> Option<u64> {
        line.checked_sub(1).and_then(|index| self.event_ids.get(index)).copied()
    }
}

#[derive(Debug)]
pub struct Flattened {
    /// The groups in order of their `maximum_attempts`.
    pub groups: Vec<Group>,
    /// How many events the ignore list dropped.
    pub ignored: usize,
}

struct Scheduled {
    maximum_attempts: u64,
    non_retryable_types: Vec<String>,
}

fn refuse<T>(event_id: u64, reason: impl Into<String>) -> Result<T, Refusal> {
    Err(Refusal { event_id: Some(event_id), reason: reason.into() })
}

/// The History in `text`, flattened per World.
pub fn flatten(text: &str) -> Result<Flattened, Refusal> {
    let history: Value = serde_json::from_str(text)
        .map_err(|error| Refusal { event_id: None, reason: format!("not JSON: {error}") })?;
    let Some(events) = history.get("events").and_then(Value::as_array) else {
        return Err(Refusal { event_id: None, reason: "no `events` array".to_owned() });
    };

    let mut groups: BTreeMap<u64, Group> = BTreeMap::new();
    let mut scheduled: BTreeMap<u64, Scheduled> = BTreeMap::new();
    // Started event id to the Scheduled event it belongs to and its attempt.
    let mut started: BTreeMap<u64, (u64, u64)> = BTreeMap::new();
    let (mut ignored, mut last) = (0, 0);

    for (index, event) in events.iter().enumerate() {
        let id = integer(event.get("eventId")).ok_or_else(|| Refusal {
            event_id: None,
            reason: format!("event {} has no integer `eventId`", index + 1),
        })?;
        if id <= last {
            return refuse(id, format!("`eventId` does not increase past {last}"));
        }
        last = id;
        let Some(kind) = event.get("eventType").and_then(Value::as_str) else {
            return refuse(id, "no `eventType`");
        };
        if IGNORED.iter().any(|prefix| kind.starts_with(prefix)) {
            ignored += 1;
            continue;
        }
        if OUT_OF_SCOPE.contains(&kind) {
            return refuse(id, format!("{kind} is out of scope: only attempt 1 is judged"));
        }

        let (name, key, attempt, extra, world) = match kind {
            "EVENT_TYPE_ACTIVITY_TASK_SCHEDULED" => {
                let attributes = attributes(event, "activityTaskScheduledEventAttributes", id)?;
                // A global deadline can end a retryable failure; the others are not judged.
                let bound = attributes.get("scheduleToCloseTimeout").and_then(Value::as_str);
                if bound.is_some_and(|bound| bound != "0s") {
                    return refuse(
                        id,
                        format!(
                            "`scheduleToCloseTimeout` {} is out of scope: time is not judged",
                            bound.unwrap_or_default()
                        ),
                    );
                }
                let policy = attributes.get("retryPolicy");
                let maximum_attempts =
                    integer(policy.and_then(|p| p.get("maximumAttempts"))).unwrap_or(0);
                if !(1..=MAX_ATTEMPTS).contains(&maximum_attempts) {
                    return refuse(
                        id,
                        format!(
                            "`retryPolicy.maximumAttempts` {maximum_attempts} is outside \
                             1..={MAX_ATTEMPTS}; an absent or 0 policy retries without bound"
                        ),
                    );
                }
                let non_retryable_types = policy
                    .and_then(|p| p.get("nonRetryableErrorTypes"))
                    .and_then(Value::as_array)
                    .map(|types| {
                        types.iter().filter_map(Value::as_str).map(str::to_owned).collect()
                    })
                    .unwrap_or_default();
                scheduled.insert(id, Scheduled { maximum_attempts, non_retryable_types });
                ("scheduled", id, 1, Map::new(), maximum_attempts)
            }
            "EVENT_TYPE_ACTIVITY_TASK_STARTED" => {
                let attributes = attributes(event, "activityTaskStartedEventAttributes", id)?;
                let key = reference(attributes, "scheduledEventId", id, &scheduled)?;
                let attempt = integer(attributes.get("attempt")).unwrap_or(0);
                if attempt > 1 {
                    return refuse(
                        id,
                        format!("Started `attempt` {attempt}: retries are compacted, not judged"),
                    );
                }
                if attempt != 1 {
                    return refuse(id, "Started has no `attempt`");
                }
                started.insert(id, (key, attempt));
                ("started", key, attempt, Map::new(), scheduled[&key].maximum_attempts)
            }
            "EVENT_TYPE_ACTIVITY_TASK_COMPLETED" | "EVENT_TYPE_ACTIVITY_TASK_FAILED" => {
                let completed = kind == "EVENT_TYPE_ACTIVITY_TASK_COMPLETED";
                let field = if completed {
                    "activityTaskCompletedEventAttributes"
                } else {
                    "activityTaskFailedEventAttributes"
                };
                let attributes = attributes(event, field, id)?;
                let key = reference(attributes, "scheduledEventId", id, &scheduled)?;
                let start = reference(attributes, "startedEventId", id, &started)?;
                let (owner, attempt) = started[&start];
                if owner != key {
                    return refuse(
                        id,
                        format!(
                            "`startedEventId` {start} belongs to the activity scheduled at \
                             {owner}, not {key}"
                        ),
                    );
                }
                let mut extra = Map::new();
                if !completed {
                    if attributes
                        .get("failure")
                        .and_then(|failure| failure.get("applicationFailureInfo"))
                        .is_none_or(|info| !info.is_object())
                    {
                        return refuse(id, "Failed has no `failure.applicationFailureInfo`");
                    }
                    extra.insert(
                        "retryable".to_owned(),
                        json!(retryable(attributes, &scheduled[&key])),
                    );
                }
                (
                    if completed { "completed" } else { "failed" },
                    key,
                    attempt,
                    extra,
                    scheduled[&key].maximum_attempts,
                )
            }
            other => return refuse(id, format!("undeclared eventType {other}")),
        };

        let phase = match name {
            "scheduled" => "SCHEDULED",
            "started" => "STARTED",
            "completed" => "COMPLETED",
            _ => "FAILED",
        };
        let mut object = Map::new();
        object.insert("activity".to_owned(), json!(key.to_string()));
        object.insert("event".to_owned(), json!(name));
        object.insert("event_id".to_owned(), json!(id));
        object.insert("attempt".to_owned(), json!(attempt));
        object.extend(extra);
        // The state the event asserts. Every countdown is `null`: no World timeout is bound.
        object.insert(
            "state".to_owned(),
            json!({
                "phase": phase,
                "attempt": attempt,
                "cancel_requested": false,
                "schedule_to_start_remaining": null,
                "start_to_close_remaining": null,
                "schedule_to_close_remaining": null,
                "heartbeat_remaining": null,
            }),
        );
        let group = groups.entry(world).or_insert_with(|| Group {
            maximum_attempts: world,
            lines: Vec::new(),
            event_ids: Vec::new(),
        });
        group.lines.push(Value::Object(object).to_string());
        group.event_ids.push(id);
    }
    Ok(Flattened { groups: groups.into_values().collect(), ignored })
}

/// The server's retry rule, not the Failed event's `retryState`, which would restate the
/// verdict the Model judges: a failure retries unless it is marked non-retryable or its type is
/// listed in the policy.
fn retryable(attributes: &Map<String, Value>, policy: &Scheduled) -> bool {
    let info = attributes.get("failure").and_then(|failure| failure.get("applicationFailureInfo"));
    let marked = info.and_then(|info| info.get("nonRetryable")).and_then(Value::as_bool);
    let kind = info.and_then(|info| info.get("type")).and_then(Value::as_str);
    !(marked.unwrap_or(false)
        || kind.is_some_and(|k| policy.non_retryable_types.iter().any(|t| t == k)))
}

fn attributes<'a>(
    event: &'a Value,
    field: &str,
    id: u64,
) -> Result<&'a Map<String, Value>, Refusal> {
    event
        .get(field)
        .and_then(Value::as_object)
        .ok_or_else(|| Refusal { event_id: Some(id), reason: format!("no `{field}`") })
}

/// The id `field` of `attributes` names, which must be a key of `known` (so an earlier event).
fn reference<T>(
    attributes: &Map<String, Value>,
    field: &str,
    id: u64,
    known: &BTreeMap<u64, T>,
) -> Result<u64, Refusal> {
    let named = integer(attributes.get(field)).unwrap_or(0);
    if known.contains_key(&named) {
        Ok(named)
    } else {
        refuse(id, format!("`{field}` {named} names no earlier event of the kind"))
    }
}

/// An int64 as protojson writes it, a string, or as a plain number.
fn integer(value: Option<&Value>) -> Option<u64> {
    match value? {
        Value::String(text) => text.parse().ok(),
        Value::Number(number) => number.as_u64(),
        _ => None,
    }
}
