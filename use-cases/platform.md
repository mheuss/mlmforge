# Platform Use-Cases

Use-cases for the Platform bounded context.

## Table of Contents

- [UC-PLATFORM-001: Withhold a refused database connection string](#uc-platform-001-withhold-a-refused-database-connection-string)
- [UC-PLATFORM-002: Guard a package against float types](#uc-platform-002-guard-a-package-against-float-types)
- [UC-PLATFORM-003: Read a UUID the way Postgres does](#uc-platform-003-read-a-uuid-the-way-postgres-does)
- [UC-PLATFORM-004: Refuse text a Postgres TEXT column cannot store](#uc-platform-004-refuse-text-a-postgres-text-column-cannot-store)
- [UC-PLATFORM-005: React to another context's saved events](#uc-platform-005-react-to-another-contexts-saved-events)
- [UC-PLATFORM-006: Read saved events without missing one that commits late](#uc-platform-006-read-saved-events-without-missing-one-that-commits-late)
- [UC-PLATFORM-007: Let only one stream own a key](#uc-platform-007-let-only-one-stream-own-a-key)
- [UC-PLATFORM-008: Read the company's time zone](#uc-platform-008-read-the-companys-time-zone)
- [UC-PLATFORM-009: Keep concurrent migration runs from interleaving](#uc-platform-009-keep-concurrent-migration-runs-from-interleaving)
- [UC-PLATFORM-010: Tell whether a cancelled migration finished](#uc-platform-010-tell-whether-a-cancelled-migration-finished)

---

### UC-PLATFORM-001: Withhold a refused database connection string

**Added:** Unreleased (HEU-867)
**Files:** `internal/platform/connstring.go` (`ConnStringError`, `PreDriverError`, `keywordKeyError`, `afterPasswordError`, `rawPlusError`, `PgxConnStringError`, `migrateSchemeError`, `migrateDriverParseError`, `migrateConnStringError`), `internal/platform/migrate.go` (`openMigration`), `internal/platform/migrate_session.go` (`dialSession`), `cmd/mlmforge/sessiontimeouts.go` (`openTreePool`), `internal/networkengine/tree_lock_postgres.go` (`PostgresTreeLocker.Lock`), `internal/platform/delivery_lock.go` (`tryDeliveryLock`), `cmd/mlmforge/resolve.go` (`resolveDBURL`), `internal/testutil/connstring.go` (`ConnStringCases`, `ResolveRefusedCases`, `ReachesDriverCases`, `RequireNoPasswordWindow`, `RequireNoDriverParseError`)

**Problem:** A driver that refuses a connection string often quotes it, or part of it, in its error. The password goes with it, to the terminal, to job logs, and to anything that walks the error chain.

**Solution:** Replace the driver's error at the call site with `ConnStringError`. It names the driver and the stage. For stage `raw-at` it also names the part. It holds nothing from the string. It has no `Unwrap`, so the raw string in the driver's error cannot be reached through the chain. pgx refusals go through `PgxConnStringError`. The migrate path checks the environment in `openMigration` and the string in `dialSession`.

**Usage:**
```go
// A new call site that parses a connection string with pgx
cfg, err := pgxpool.ParseConfig(connString)
if err != nil {
    return fmt.Errorf("open the report pool: %w", platform.PgxConnStringError(err))
}

// A caller deciding what to log or tag
var cse *platform.ConnStringError
if errors.As(err, &cse) {
    // cse.Driver(), cse.Stage() and cse.Part() are safe to log or tag. err.Error() holds no part of the string.
}
```

A test for a new call site runs the shared cases and checks the text, the chain and the full message:

```go
for _, tc := range testutil.ConnStringCases() {
    if tc.PgxStage == "" {
        continue
    }
    // call the site with tc.ConnString, then:
    testutil.RequireNoPasswordWindow(t, fmt.Sprintf("%v\n%+v", err, err), tc.Password, want, tc.WithoutPassword())
    testutil.RequireNoDriverParseError(t, err)
    require.EqualError(t, err, want)
}
```

**Notes:** Run the password-window and chain checks before the full-text check, so a mutation shows each one failing on its own. What each driver does with a refused string, and which test pins it, is in `docs/development/connection-strings.md`. Before `mlmforge migrate`, `mlmforge tree` or `mlmforge events` opens a driver, `resolveDBURL` runs `PreDriverError`. A call site that does not go through `resolveDBURL` is not covered. `PreDriverError` refuses a `postgres://` or `postgresql://` scheme that is not all lowercase. It also refuses a raw `@` after the host part. A raw `/`, `?` or `#` in a password puts the userinfo's closing `@` there. It also refuses a non-URL string whose first keyword key no parameter name can hold, outside a `_pq_.` protocol option. It refuses any query key or `&` after `password`. It refuses a raw `+` in a query password.

---

### UC-PLATFORM-002: Guard a package against float types

**Added:** Unreleased (HEU-981)
**Files:** `internal/testutil/floatidents.go` (`FindFloatIdents`), `internal/commerce/float_guard_test.go` (`TestNoFloatInCommerce`), `internal/financial/float_guard_test.go` (`TestNoFloatInFinancial`), `internal/networkengine/float_guard_test.go` (`TestNoFloatOnTheDecimalBoundary`)

**Problem:** A `float64` money or volume field rounds values that must stay exact, and the next author copies it.

**Solution:** Two guards exist, and they make different trade-offs. `FindFloatIdents` parses every non-test Go file in one directory and reports each `float32` or `float64` identifier with its owner. It sees nothing that has no float identifier, such as `NullFloat64` or an untyped literal. `TestNoFloatOnTheDecimalBoundary` scans a listed set of files with a regex. It catches `NullFloat64`, `NewFromFloat` and `ParseFloat`, but only in the files it lists. HEU-1006 asks whether to converge them.

**Usage:**
```go
func TestNoFloatInOrders(t *testing.T) {
	found, err := testutil.FindFloatIdents(".", nil)

	require.NoError(t, err)
	assert.Empty(t, found, "float32 or float64 in the non-test Go files of this package")
}
```

**Notes:** An owner is `Type.Field` for a struct field, `Type.Method` for a method, and the function name for a plain function. A legitimate float is excused by naming its owner in the exception set, for example `map[string]bool{"Rate.Ratio": true}`. See the guard limit noted on HEU-531.

### UC-PLATFORM-003: Read a UUID the way Postgres does

**Added:** Unreleased (HEU-944)
**Files:** `internal/platform/uuid.go` (`CanonicalUUID`)

**Problem:** A memory twin that parses ids with `uuid.Parse` matches spellings Postgres refuses, and misses spellings Postgres accepts.

**Solution:** `CanonicalUUID` returns the lowercase hyphenated form of a string Postgres's uuid input accepts. It reports false for anything Postgres would refuse. It accepts braces around the id and a hyphen after any group of four hex digits. It refuses a `urn:uuid:` prefix and a value wrapped in characters that are not braces.

**Usage:**
```go
key, ok := platform.CanonicalUUID(id)
if !ok {
    return fmt.Errorf("save widget: id %q is not a UUID; nothing was written", id)
}
store[key] = widget
```

**Notes:** The memory event store, the memory tree store and the memory snapshot store use it. The memory snapshot store refuses a rejected id on every method, reads included, as Postgres does. The memory tree store refuses a rejected id on its write methods. On reads it passes the id through unchanged. HEU-1018 asks whether reads should refuse too. HEU-1019 covers the tree consumer's gate, which does not check `tree_id`.

---

### UC-PLATFORM-004: Refuse text a Postgres TEXT column cannot store

**Added:** Unreleased (MLM-1154)
**Files:** `internal/platform/text.go` (`TextProblem`)

**Problem:** A memory twin that accepts any Go string stores text that Postgres refuses, so the twin and the real store disagree.

**Solution:** `TextProblem` returns why a string cannot go in a `TEXT` column, or an empty string when it can. Postgres refuses invalid UTF-8 and a NUL byte, both with SQLSTATE 22021. Invalid UTF-8 is reported first, as "is not valid UTF-8". A NUL byte is reported as "holds a NUL byte". The result is a fragment, so each caller adds its own context in front of it.

**Usage:**
```go
if problem := platform.TextProblem(name); problem != "" {
    return fmt.Errorf("save widget: name %q %s; nothing was written", name, problem)
}
```

**Notes:** It checks a Go string bound for a `TEXT` column. Raw JSON bound for `jsonb` needs a different check, because a NUL arrives there as a `\u0000` escape rather than a byte. U+FFFD is valid UTF-8, so `TextProblem` accepts it.

---

### UC-PLATFORM-005: React to another context's saved events

**Added:** Unreleased (MLM-1313)
**Files:** `internal/platform/delivery.go` (`Subscriber`, `Deliverer`, `ErrNotReady`, `UnreleasedConnError`), `internal/platform/conn_counter.go` (`CountPoolConns`), `cmd/mlmforge/events.go` (`newEventsCmd`)

**Problem:** A context has to act on events another context saved, without missing one and without one bad event stopping the rest.

**Solution:** Write a function that takes the pool and returns a `platform.Subscriber`, as below. In `newEventsCmd`, put it in the `[]subscriberFor` list passed to `newEventsCmdWith`. `newCaseSubscriber` is the one there today. `Handle` returns nil when the event is handled. It returns `ErrNotReady` when the event cannot be handled yet, and any other error for a fault. Both kinds of error park the event. Later runs retry it before new events.

**Usage:**
```go
func newReceiptSubscriber(pool *pgxpool.Pool) platform.Subscriber {
    receipts := financial.NewReceipts(pool)
    return platform.Subscriber{
        Name:       "financial-receipts",
        Categories: []string{"order"},
        Handle: func(ctx context.Context, e platform.Event) error {
            ready, err := receipts.CaughtUpTo(ctx, e)
            if err != nil {
                return fmt.Errorf("check whether receipts have caught up: %w", err)
            }
            if !ready {
                return platform.ErrNotReady
            }
            return receipts.ApplyOnce(ctx, e)
        },
    }
}
```

`Receipts` stands for the code that reacts. It is not in the codebase.

**Notes:**
- `Handle` must accept the same event twice.
- `Handle` must release every connection it takes from the pool, on every path, a panic included. `pgx.BeginFunc` does this for a transaction. A run that finds one not released stops with an `UnreleasedConnError`. See ADR-028.
- Don't share the run's pool with anything but the subscriber. Pass its config to `CountPoolConns` before you open it. The run refuses a pool whose config holds no counter. If you call it after the pool is open, the run reports no leak. The check after each call counts every connection that was taken and not released. A goroutine `Handle` starts must give back its connection before `Handle` ends. The function that builds the subscriber must keep none.
- A panic in `Handle` parks the event as `failed`. The stack trace is in `event_deliveries_parked.last_error`. The command prints only the first line.
- Return `ErrNotReady` only when the event will become ready without a fix. It does not change the exit code. Its text is not saved. Return a failed read as its own error.
- `Handle` receives every event type in its categories. Return nil for a type the subscriber ignores on purpose. Return an error for a type it does not know. The event then parks as `failed`. Later events with its key wait until the subscriber handles that type. Returning nil would count the event as handled. It would be lost. `operations-cases` works this way.
- Order holds within one key. The key is the stream name after its first hyphen. `tree-X` and `refusal-X` share a key. One parked event holds up both. See ADR-028.
- The name is the saved position. Renaming a subscriber starts it from the first event. A first run also starts there. A category added later starts from the saved position instead.

---

### UC-PLATFORM-006: Read saved events without missing one that commits late

**Added:** Unreleased (MLM-1313)
**Files:** `internal/platform/interfaces.go` (`DeliverySource`), `internal/platform/eventstore_postgres.go`, `internal/platform/eventstore_memory.go`

**Problem:** Two saves can overlap. The one with the higher position can commit first. A reader that remembers the higher position never sees the lower one.

**Solution:** `SafePosition` returns a position that no later save can land at or below. `ReadRange` reads the events in the given categories up to that position.

**Usage:**
```go
upTo, err := source.SafePosition(ctx)
if err != nil {
	return err // try again later, not in a tight loop
}
events, err := source.ReadRange(ctx, []string{"tree"}, saved, upTo, 100)
if err != nil {
	return err
}
for _, e := range events {
	if err := handle(ctx, e); err != nil {
		return err
	}
	saved = e.GlobalPosition
}
return savePosition(ctx, saved)
```

**Notes:**
- To act on another context's events, use UC-PLATFORM-005. It already does this.
- Never save a position above `upTo`.
- Save the position of the last event handled. With a limit, a batch can stop short of `upTo`. Saving `upTo` then would skip the events not yet read.
- `handle` must accept the same event twice. When it returns an error, the example saves nothing. The next run repeats the events that batch already handled.
- In Postgres, `SafePosition` waits up to 2 seconds for open saves. New saves queue behind it.
- Any code that inserts into the events table must take the shared append lock.
- See "Safe Read Position" in `content/design-rationale/016-eventstore-design.md`.

---

### UC-PLATFORM-007: Let only one stream own a key

**Added:** Unreleased (MLM-1346)
**Files:** `internal/platform/event_claims.go`, `internal/platform/eventstore_postgres.go`, `internal/platform/eventstore_memory.go`, `migrations/000022_create_event_claims.up.sql`

**Problem:** Two streams must not both use the same name or ID. A check before the save does not stop two saves at the same moment.

**Solution:** Set `ClaimKey` on the event. The first stream to save an event with a key owns it. `Append` refuses the key from any other stream with a `ClaimTakenError` and stores nothing.

**Usage:**
```go
event.ClaimKey = "coupon:" + code
err := events.Append(ctx, "coupon-"+couponID, 0, []platform.NewEvent{event})
var taken *platform.ClaimTakenError
if errors.As(err, &taken) {
	return fmt.Errorf("code %s is taken by %s", code, taken.Stream)
}
```

**Notes:**
- Start the key with a prefix that no other use has. Network Engine uses `structure:`.
- Give one spelling to each value, such as a lowercase UUID. Two spellings are two keys.
- An append takes one key at most. A key holds 255 bytes at most.
- No code frees a key. Deleting the events by hand leaves its row in `event_claims`.
- The claim commits with the events. An append that does not commit claims nothing.

---

### UC-PLATFORM-008: Read the company's time zone

**Added:** Unreleased (MLM-1375)
**Files:** `internal/platform/timezone_store.go`, `internal/period/zones.go`, `cmd/mlmforge/timezone.go`, `migrations/000024_create_company_time_zones.up.sql`

**Problem:** A pay period starts and ends at midnight in the company's time zone. The company can change its zone, and past periods must not move.

**Solution:** `TimeZoneStore.Load` returns the company's zones as a `*period.Zones`. `Sequence.Bounds` uses them to give a period's start and end. `Zones.DateOf` turns a clock time into the company's date.

**Usage:**
```go
zones, err := platform.NewTimeZoneStore(pool).Load(ctx)
if errors.Is(err, platform.ErrNoTimeZone) {
	return err // an admin has to run mlmforge timezone set
}
if err != nil {
	return err
}
today := zones.DateOf(now)
start, end := periods.Bounds(today, zones) // periods is the plan's *period.Sequence
```

**Notes:**
- Load the zones once for a run and use them for the whole run. Load them again for the next run.
- **Never fall back to UTC when `Load` fails.** A period paid on the wrong zone cannot be moved later.
- A period holds its start and not its end.
- Do not build a period start or end with `time.Date`. Outside `internal/period`, a guard test refuses `time.Date` in any non-test file it does not list.
- `mlmforge timezone set` records a change, and `mlmforge timezone show` prints every change. "Period start and end" in `docs/development/network-engine.md` says how to cancel one that has not applied yet.
- `timezone set` takes `UTC` or a place, such as `America/Denver`. It refuses names under `Etc/`, because their sign is reversed. `Etc/GMT+7` is seven hours behind UTC.
- The name has to match the zone's exact spelling, capitals included. Linux refuses `america/denver`. A machine whose disk ignores case can save it, and a Linux server then cannot load the history.
- Related: UC-NET-010, UC-NET-058, UC-COM-002. ADR-032 has the rules for a change.

---

### UC-PLATFORM-009: Keep concurrent migration runs from interleaving

**Added:** Unreleased
**Files:** `internal/platform/migrate_session.go`, `internal/platform/migrate.go`, `internal/platform/migrate_stop.go`

**Problem:** Two deployment processes can start together. A lock released after each file would let them alternate migrations.

**Solution:** Call `MigrateUp` once for the directory. It acquires the application advisory lock and holds the migration driver lock across steps on the same PostgreSQL session. Supply a `LockWait` callback to explain the wait.

**Usage:**
```go
return platform.MigrateUp(ctx, dbURL, directory, func(pid int) {
	if pid == 0 {
		log.Print("waiting for the migration lock")
		return
	}
	log.Printf("waiting for migration backend %d", pid)
})
```

**Notes:** A zero PID means the holder could not be identified. The callback reports contention. The caller can cancel the context to stop waiting.

---

### UC-PLATFORM-010: Tell whether a cancelled migration finished

**Added:** Unreleased
**Files:** `internal/platform/migrate.go`, `internal/platform/migrate_stop.go`, `internal/platform/migrate_errors.go`

**Problem:** A stop request during the last file can arrive just before the database records success.

**Solution:** `MigrateUp` checks cancellation between files and reads the version record after a stop. Use `SplitRelease` to report cleanup failures separately and inspect the remaining error for a `StoppedError`.

**Usage:**
```go
err := platform.MigrateUp(ctx, dbURL, directory, nil)
releases, outcome := platform.SplitRelease(err)
for _, failure := range releases {
	log.Printf("migration cleanup: %v", failure)
}
var stopped *platform.StoppedError
if errors.As(outcome, &stopped) {
	reportProgress(stopped.Before, stopped.After)
}
return err
```

**Notes:** If the last file finished and the record is clean and current, the migration succeeded. Check `After.Err` before trusting the recorded version. An interrupted connection or lock wait can return `InterruptedError` instead. Preserve the original error so cleanup failures reach the caller.
