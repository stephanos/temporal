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
build or `make model-*` target in this repository, and uncommitted framework edits are checked
from the Umpire checkout.

The Go code that imported the framework (`temporal/act`, `tools/canary` and the committed guest's
module) is archived with it.

## Activity conformance module

[`model/conformance/activity`](../conformance/activity/README.md) is a nested Go module, so the
root `go.mod` still names no Umpire module. It replaces Temporal with this checkout (`../../..`),
`github.com/temporalio/umpire/hosts/go` with the sibling `../umpire/hosts/go`, and the Activity
Model's generated Go with its git-ignored `gen/activity`. Run Go only from that module, with
`GOWORK=off`. From this checkout (`mise -C` runs in the Umpire checkout, so every path is
absolute, and the tests run only after generation succeeds):

```sh
temporal=$(pwd -P) umpire=$(cd ../umpire && pwd -P)
mise -C "$umpire" exec -- cargo run -q --manifest-path "$umpire/Cargo.toml" -p umpire-cli -- \
  gen-go "$temporal/model/python/activity.py" \
  --out "$temporal/model/conformance/activity/gen/activity" \
  --module temporal.local/umpire/activity &&
  cd "$temporal/model/conformance/activity" &&
  GOWORK=off go test -json -tags test_dep -ldflags=-w -count=1 ./...
```

`make umpire-check-model-slice` runs that command and requires a pass record for each listed
test. It is the one Model test here that needs a cluster.

## Update conformance module

[`model/conformance/update`](../conformance/update/README.md) is a second nested Go module with
the same replaces, for the Update Model's generated Subject and transition cover. It drives the
unmodified `service/history/workflow/update` package in process, so it starts no cluster.
`make umpire-check-update-conformance` generates its two git-ignored Go modules (`gen/update`,
and `gen/updateintent` with the intent variant's refutations as records), runs the module's tests
with `GOWORK=off` and requires a pass record for each listed test.

CI support remains separate future work; local passing checks do not establish public CI
compatibility.
