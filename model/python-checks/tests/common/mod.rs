//! What the checks share: the project's Model sources, lowered with its `stdlib/` imports, a World
//! string bound by field name, and the exact source edits of the seeded controls.
//!
//! A World is written `maximum_attempts/schedule_to_start,start_to_close,schedule_to_close,
//! heartbeat_timeout` ([`WORLD_FIELDS`]), with `none` for an absent timeout. The Update Model has
//! no World, and binds none ([`bind_world`]).

#![allow(dead_code, reason = "each test binary uses a subset")]

use std::collections::BTreeMap;
use std::ffi::OsString;
use std::fs;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicUsize, Ordering};

use umpire_frontend::{Compiled, ModulePath, Project};
use umpire_ir::{self as ir, SourceFile, WorldBinding, validate};

/// The World fields in the order a World string gives them, bound by name.
pub const WORLD_FIELDS: [&str; 5] = [
    "maximum_attempts",
    "schedule_to_start",
    "start_to_close",
    "schedule_to_close",
    "heartbeat_timeout",
];

/// The project file at `path`, relative to its root.
pub fn read(path: &str) -> String {
    let path = project_root().join(path);
    fs::read_to_string(&path).unwrap_or_else(|error| panic!("{}: {error}", path.display()))
}

/// The source of the project's Model file `module`.
pub fn source(module: &str) -> String {
    let path = project_root().join(format!("{module}.py"));
    fs::read_to_string(&path).unwrap_or_else(|error| panic!("{}: {error}", path.display()))
}

/// `source` compiled as the project's module `module`, with the project modules it imports.
pub fn compile(module: &str, source: &str) -> Compiled {
    let file = SourceFile { id: 1, path: format!("{module}.py"), sha256: vec![0; 32] };
    Project::new(project_root())
        .compile_source(source, &file, &ModulePath::module(module))
        .into_result()
        .unwrap_or_else(|diagnostics| panic!("{module}: refused: {diagnostics:#?}"))
}

/// The Model of `module`, lowered with the project modules it imports and validated.
pub fn lower(module: &str) -> ir::Model {
    let document = compile(module, &source(module)).into_document();
    validate(&document).unwrap_or_else(|error| panic!("{module}: validate() refuses: {error:?}"));
    document.model.unwrap_or_else(|| panic!("{module}: no Model"))
}

/// The binding of `world` to the Model's World fields, matched by name to [`WORLD_FIELDS`].
pub fn bind(model: &ir::Model, world: &str) -> WorldBinding {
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

/// [`bind`] for a Model with a World, and the empty binding for one without (`None`).
pub fn bind_world(model: &ir::Model, world: Option<&str>) -> WorldBinding {
    match world {
        Some(world) => bind(model, world),
        None => {
            assert!(model.world.is_none(), "the Model has a World: bind one");
            WorldBinding { values: Vec::new() }
        }
    }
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

/// `source` with `original`, which must occur there exactly once, replaced by `replacement`. A
/// later edit of the Model that removes or repeats the text fails the control that seeds it,
/// rather than leaving the control equal to the healthy source.
pub fn mutant(source: &str, original: &str, replacement: &str) -> String {
    let found = source.matches(original).count();
    assert_eq!(found, 1, "the mutated text occurs {found} times, not once: {original:?}");
    source.replacen(original, replacement, 1)
}

/// [`mutant`] within the part of `source` from `begin` up to `end`, each of which must occur
/// once, so a text shared by several methods is edited in the one named.
pub fn mutant_in(
    source: &str,
    begin: &str,
    end: &str,
    original: &str,
    replacement: &str,
) -> String {
    let at = |marker: &str| {
        let found = source.matches(marker).count();
        assert_eq!(found, 1, "the marker occurs {found} times, not once: {marker:?}");
        source.find(marker).unwrap_or_default()
    };
    let (start, stop) = (at(begin), at(end));
    assert!(start < stop, "{begin:?} does not precede {end:?}");
    let region = mutant(&source[start..stop], original, replacement);
    format!("{}{region}{}", &source[..start], &source[stop..])
}

/// Every scenario group of the project: its test file, its group, the World it needs (`None`
/// for the project default), and how many tests it passes.
pub const GROUPS: [(&str, &str, Option<&str>, usize); 6] = [
    ("tests_activity.py", "regression", None, 7),
    ("tests_activity.py", "deadlines", Some("3/none,3,none,2"), 3),
    ("tests_protocol.py", "regression", None, 4),
    ("tests_protocol.py", "heartbeat", Some("2/none,none,none,1"), 2),
    ("tests_protocol.py", "deadlines", Some("3/none,3,none,2"), 3),
    ("tests_update.py", "regression", None, 21),
];

/// `umpire test`, run in-process on `group` of `file` under `world`, in a copy of the project
/// with each `(path, source)` of `edits` written over its file: the exit status and the report.
pub fn scenarios(
    edits: &[(&str, &str)],
    file: &str,
    group: &str,
    world: Option<&str>,
) -> (u8, String) {
    static COPIES: AtomicUsize = AtomicUsize::new(0);
    let root = project_root();
    let copy = Path::new(env!("CARGO_TARGET_TMPDIR")).join(format!(
        "python-{}-{}",
        std::process::id(),
        COPIES.fetch_add(1, Ordering::Relaxed)
    ));
    for directory in ["", "stdlib"] {
        fs::create_dir_all(copy.join(directory)).unwrap_or_else(|error| panic!("{error}"));
        for entry in fs::read_dir(root.join(directory)).unwrap_or_else(|error| panic!("{error}")) {
            let path = entry.unwrap_or_else(|error| panic!("{error}")).path();
            let name = path.file_name().unwrap_or_else(|| panic!("{}", path.display()));
            let kept = path.extension().is_some_and(|extension| extension == "py")
                || name == "pyproject.toml";
            if kept && path.is_file() {
                fs::copy(&path, copy.join(directory).join(name))
                    .unwrap_or_else(|error| panic!("{}: {error}", path.display()));
            }
        }
    }
    for (path, source) in edits {
        fs::write(copy.join(path), source).unwrap_or_else(|error| panic!("{path}: {error}"));
    }
    let mut args = vec![OsString::from("test"), OsString::from("--group"), OsString::from(group)];
    if let Some(world) = world {
        let (attempts, timeouts) = world.split_once('/').unwrap_or_else(|| panic!("{world}"));
        let values = std::iter::once(attempts).chain(timeouts.split(','));
        for (field, value) in WORLD_FIELDS.into_iter().zip(values) {
            args.push(OsString::from("--world"));
            args.push(OsString::from(format!("{field}={value}")));
        }
    }
    args.push(copy.join(file).into_os_string());
    let (mut stdout, mut stderr) = (Vec::new(), Vec::new());
    let status = umpire_cli::run(args, &mut stdout, &mut stderr);
    let report =
        format!("{}{}", String::from_utf8_lossy(&stdout), String::from_utf8_lossy(&stderr));
    (status, report)
}

/// The tests that fail, as `file::name`, over every group of [`GROUPS`] with `edits` applied.
pub fn failing(edits: &[(&str, &str)]) -> Vec<String> {
    failing_in(edits, |_| true)
}

/// [`failing`] over the groups of the test files `selected` admits.
pub fn failing_in(edits: &[(&str, &str)], selected: impl Fn(&str) -> bool) -> Vec<String> {
    let mut failed = Vec::new();
    for (file, group, world, _) in GROUPS.into_iter().filter(|(file, ..)| selected(file)) {
        let (_, report) = scenarios(edits, file, group, world);
        for line in report.lines().filter(|line| line.contains(": failed")) {
            let name = line.rsplit('/').next().unwrap_or(line);
            failed.push(name.split(": failed").next().unwrap_or(name).to_owned());
        }
    }
    failed
}

pub fn project_root() -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR")).join("../python")
}

pub fn framework_root() -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR")).join("../../../umpire")
}
