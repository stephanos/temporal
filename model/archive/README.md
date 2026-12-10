# Archived Wasm/Rust live path

`wasm-live/` holds the live path of the Temporal consumer that stopped building when the sibling
Umpire framework moved to its Python front end and dropped the Rust crates and the Go host
packages this path imported. It was archived on 2026-12-09 (fn-283 readiness decision D5). The
files are read-only provenance: nothing builds or tests them, and no gate reads them. Their last
building state is in Git history. The canary, the Temporal Driver and the committed guest followed
on 2026-12-10.

Paths under `wasm-live/` mirror the original repository paths.

| Archived | What it was |
| --- | --- |
| `model/Cargo.toml`, `Cargo.lock`, `.cargo/`, `.config/`, toolchain and lint settings | the Model's Cargo workspace |
| `model/{api,annotate,realization,guest,testing,dev,scripts,proto}` | its crates, the Wasm guest, the xtask gate and the Temporal protobuf annotations |
| `model/hosts/go/` | probes, `activityrelations`, `reference/worker`, generated Temporal protobuf bindings and their tests |
| `tools/umpire/` | the `cmd/umpire` Runner command and `temporaldriver` |
| `tests/` | the tagged Testpilot Model, canary and novelty tests |
| `model/hosts/go/{guest.go,umpire_temporal_guest.wasm}` and the rest of that module | `umpire.local/temporal`, the committed Temporal guest `tools/canary` loaded; the guest can no longer be regenerated |
| `common/testing/testpilot/temporal/act` | the Runner's Temporal Driver |
| `tools/canary/` | the production canary |
| `build-wiring/` | the removed Makefile targets and mise gate tasks, with their comments |

`go.mod` here only keeps the archived Go files out of the server module's `./...`.

## What stayed in place

- `model/feature/`, `model/shared/` and `model/foundation/`: the Rust Model sources, read as
  specification input by the fn-283 port. Without the Cargo workspace they do not compile. Their Rust
  module root is `wasm-live/model/realization/src/lib.rs`, whose `#[path]` links resolve under
  `wasm-live/model/`, so they no longer reach these directories.
