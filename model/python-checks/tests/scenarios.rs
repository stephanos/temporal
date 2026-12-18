//! Every scenario group of the project passes on its World ([`common::GROUPS`]), run in-process
//! through `umpire test`. The groups beside the default need their own World, so only this check
//! runs them: the `deadlines` group is what guards `stdlib/deadlines.py`'s priority order.

mod common;

use common::{GROUPS, scenarios};

#[test]
fn every_group_passes_on_its_world() {
    for (file, group, world, passed) in GROUPS {
        let (status, report) = scenarios(&[], file, group, world);
        assert_eq!(status, 0, "{file} {group}: {report}");
        assert!(report.contains(&format!("\n{passed} passed")), "{file} {group}: {report}");
    }
}
