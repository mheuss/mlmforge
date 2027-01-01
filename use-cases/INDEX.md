# Use-Case Catalog

## Purpose

Prevent code duplication by documenting existing solutions organized by business domain. When implementing new features, check here first to discover if the problem has already been solved.

## Domains

| Domain | Problems covered | Primary code |
|--------|------------------|--------------|
| [Commerce](commerce.md) | Order imports, duplicate orders, volume, refunds and chargebacks | `internal/commerce/` |
| [Configuration](configuration.md) | Plan validation, currency precision and replay identity | `internal/config/` |
| [Network Engine](network-engine.md) | Tree changes, ranks, commissions, worker communication and recovery | `internal/networkengine/`, `engine/network-engine/src/` |
| [Operations](operations.md) | Tracking people waiting for placement | `internal/operations/` |
| [Platform](platform.md) | PostgreSQL, event delivery, company time zones and migrations | `internal/platform/` |

Financial, Identity, Engagement and Portals have no catalog entries yet.

## How to Use

1. Before implementing a feature, search this index for related domains
2. Open the domain file and scan existing use-cases
3. If a similar solution exists, reuse or extend it
4. After implementing a new feature, document it here (see [FORMAT.md](FORMAT.md))
