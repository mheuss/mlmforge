# Development Notes

Implementation patterns and conventions for active subsystems. Read the relevant file before working on a subsystem.

These notes cover *how* to work within a subsystem. For *why* the subsystem is designed the way it is, see [`content/design-rationale/`](../../content/design-rationale/INDEX.md).

| Area | File | Related design rationale |
|------|------|--------------------------|
| Network Engine | [network-engine.md](network-engine.md) | [003](../../content/design-rationale/003-network-engine-design.md), [007](../../content/design-rationale/007-unilevel-tree-implementation.md), [017](../../content/design-rationale/017-commission-calculation-architecture.md), [020](../../content/design-rationale/020-tree-topology-separation.md), [030](../../content/design-rationale/030-sponsor-continuity-on-removal.md) |
| Config Types (Go/Rust alignment) | [config-types.md](config-types.md) | [028](../../content/design-rationale/028-commission-config-from-validated-state.md) |
| Postgres Stores (Go/Postgres seams) | [postgres-stores.md](postgres-stores.md) | [027](../../content/design-rationale/027-provenance-as-primary-data.md) |

## Practice

Cross-cutting, not tied to a subsystem.

| Topic | File |
|---|---|
| Checking that a test can fail | [mutation-checks.md](mutation-checks.md) |
| Test doubles | [test-doubles.md](test-doubles.md) |
| A green that covered nothing | [green-about-nothing.md](green-about-nothing.md) |
| A pinned total two merged branches both raised | [merged-totals.md](merged-totals.md) |
| Guards in shell scripts | [shell-guards.md](shell-guards.md) |
| Argument rules on cobra commands | [cobra-commands.md](cobra-commands.md) |
| Database connection strings a driver refuses | [connection-strings.md](connection-strings.md) |
