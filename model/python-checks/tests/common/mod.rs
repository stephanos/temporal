//! What the checks share: the project's Model sources, lowered with its `lib/` imports, a World
//! string bound by field name, and the exact source edits of the seeded controls.
//!
//! A World is written `maximum_attempts/schedule_to_start,start_to_close,schedule_to_close,
//! heartbeat_timeout` ([`WORLD_FIELDS`]), with `none` for an absent timeout.

#![allow(dead_code, reason = "each test binary uses a subset")]

use std::collections::BTreeMap;
use std::fs;
use std::path::{Path, PathBuf};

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

pub fn project_root() -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR")).join("../python")
}

pub fn framework_root() -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR")).join("../../../umpire")
}
