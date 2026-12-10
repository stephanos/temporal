# Temporal Model host

This module, `umpire.local/temporal`, holds the committed Temporal guest, exposed by
`temporal.Guest()` for `tools/canary`. The guest can no longer be regenerated: its Rust workspace,
the probes and the reference worker executors are [archived](../../archive/README.md).

Run the module's tests from this directory with `CGO_ENABLED=0 go test -tags test_dep ./...`.
