# Operations Use-Cases

Use-cases for the Operations bounded context.

## Table of Contents

- [UC-OPS-001: Keep track of who is waiting for a place in a tree](#uc-ops-001-keep-track-of-who-is-waiting-for-a-place-in-a-tree)

---

### UC-OPS-001: Keep track of who is waiting for a place in a tree

**Added:** Unreleased (MLM-1314)
**Files:** `internal/operations/interfaces.go` (`CaseManager`), `internal/operations/cases.go`, `internal/operations/cases_postgres.go`, `cmd/mlmforge/casesubscriber.go`, `cmd/mlmforge/cases.go`

**Problem:** An admin has to see everyone waiting for a place in any tree and how each wait ended.

**Solution:** `CaseManager` keeps one open case per person per tree, with a history. `mlmforge events deliver` turns tree and refusal events into notices for `Handle`, which opens, updates, closes or reopens cases. `mlmforge cases` lists, shows and withdraws them.

**Usage:**
```go
cases := operations.NewPostgresCases(pool)
waiting, err := cases.ListOpen(ctx, operations.CaseFilter{TreeID: tree})
if err != nil {
	return err
}
for _, c := range waiting {
	if c.SponsorWaiting {
		continue // place the sponsor first, so this person keeps them
	}
	offerPlacement(c)
}
```

**Notes:**
- `Handle` can be given the same notice twice, or from two processes at once. The second one changes nothing.
- A placement handled after its own rejection changes nothing.
- `SponsorWaiting` covers only the direct sponsor. `tree place-from-tank` also refuses when its search up the line reaches a waiting sponsor before one who is in the tree. `--skip-waiting-sponsor` turns that off.
- `Withdraw` closes a `refused_placement` case only. Its error wraps a `*CaseNotWithdrawableError` for a `tank` case or a closed one.
- Nothing checks the admin a withdrawal names. The history records them as unverified.
- A person placed at the first try has no case. If that placement is later rejected, they are in no tree and `ListOpen` leaves them out.
- Cases are only as current as the last delivery. `platform.LastDelivery` says when that was.
- Nothing deletes a case. MLM-781 decides how long to keep them.
- Related: UC-PLATFORM-005, UC-NET-048.
