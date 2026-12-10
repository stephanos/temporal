# Local paired checkout

Umpire is internal. The public Temporal branch cannot access it, so this integration
currently works locally. The owner has deferred GitHub workflow integration;
no Umpire checkout action, CI credential or revision variable is required.

Place both repositories under one parent directory:

```text
<dev-root>/
  temporal/
  umpire/
```

Temporal's `go.mod` neither requires nor replaces an Umpire module, so its Go build needs no
sibling checkout. A parent `go.work` is optional; one that exists must use `./temporal`, or run Go
with `GOWORK=off`.

## Current state

The Wasm/Rust live path is [archived](../archive/README.md). There is no Cargo workspace, guest
build, `make model-*` target or live Model test in this repository, and uncommitted framework
edits are checked from the Umpire checkout.

The Go code that imported the framework (`temporal/act`, `tools/canary` and the committed guest's
module) is archived with it.

CI support remains separate future work; local passing checks do not establish public CI
compatibility.
