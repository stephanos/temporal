# Testpilot

Testpilot is what remains of the Go test runtime after fn-228 made the Runner the one host loop.
It holds the Temporal mechanics that loop acted through. The Runner's Temporal Driver,
`temporal/act`, is [archived](../../../model/archive/README.md) with the rest of the live path, so
nothing here drives a Run.

| Package | Job |
| --- | --- |
| `temporal/provision` | Registers and removes a namespace for a Driver configured to create one. |
| `temporal/control` | `DeliveryGate`, which holds one activity dispatch at the server's test hook until released. |
| `duration` | Checked conversion between protobuf durations and whole milliseconds. |

The package root holds tests only: `TestTestpilotDependencyBoundary`, which keeps Testpilot from
importing a Model host, `tests/` or `tools/umpire`, and the protocol schema checks
`make umpire-check-testpilot-protocol` runs over `proto/internal/temporal/server/api/testpilot/v1`.

fn-228.6 retired the Case runtime: the root facade (`Prepare`, `PreparedCase`), the Program
interpreter (`internal/execution`), the CEL expression IR (`internal/ir`, `cel`, `predicate`),
Contract verification (`internal/verification`, `contract`), `casefile`, `recordedrun`,
`evaluation`, `publish`, `campaign`, `replay` and the Case Temporal Driver (`temporal`,
`temporal/{server,worker,binding,internal}`). The coverage they carried and its Runner
replacements are mapped in fn-228.6's coverage map; workflow, Nexus and workflow-scheduled
activity behaviour has no Runner Driver yet.
