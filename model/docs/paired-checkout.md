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

Temporal's `go.mod` replaces `github.com/temporalio/umpire/hosts/go` with `../umpire/hosts/go`
and `umpire.local/temporal` with `./model/hosts/go`. A parent `go.work` is optional; one that
exists must use `./temporal`, or run Go with `GOWORK=off`.

## Current state

The Wasm/Rust live path is [archived](../archive/README.md). There is no Cargo workspace, guest
build, `make model-*` target or live Model test in this repository, and uncommitted framework
edits are checked from the Umpire checkout.

These packages still import framework packages that no longer exist, so `go build ./...` and
`go vet ./...` fail on them with or without the sibling checkout:

- `common/testing/testpilot/temporal/act`
- `tools/canary/{authority,cmd/umpire-canary,controller,preflight,testharness}`

The tests of `common/testing/testpilot` and `tools/canary` that list the dependencies of those
packages fail for the same reason.

CI support remains separate future work; local passing checks do not establish public CI
compatibility. A checkout without the sibling `../umpire` cannot resolve
`github.com/temporalio/umpire/hosts/go`, so `go list -m all` fails there with a missing
replacement directory.
