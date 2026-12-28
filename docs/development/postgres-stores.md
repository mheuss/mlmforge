# Postgres Stores

How to write a Go store against Postgres in this codebase. The first section is
the rule for testing a store pair. Every entry after it cost real debugging and
is invisible until it bites.

## Pair the implementations through one suite

Most store interfaces here have a memory twin for unit tests and a Postgres
twin for production. These have only a Postgres one: `CaseManager` in
Operations, `OrderStore` and `RefundStore` in Commerce, and `BoardStore` and
`StreamlineStore` in Network Engine.

**A new memory/Postgres store pair has one test body that takes a constructor and runs against both twins.**

The body asks the constructor for each store it needs, and each twin's test
function hands it that twin's constructor.

```go
func TestMemoryCommissionRunStore(t *testing.T) {
	runCommissionRunStoreSuite(t, func(t *testing.T) CommissionRunStore {
		return NewMemoryCommissionRunStore()
	})
}

func TestPostgresCommissionRunStore(t *testing.T) {
	if pgContainer == nil {
		t.Skip("postgres container unavailable")
	}
	runCommissionRunStoreSuite(t, func(t *testing.T) CommissionRunStore {
		return NewPostgresCommissionRunStore(pgContainer.NewPool(t))
	})
}
```

`runCommissionRunStoreSuite` is the worked example. Each case asks the
constructor for a fresh store, so no case sees rows an earlier case wrote.

Twins tested separately drift. These defects shipped that way. In each, the
memory twin did something Postgres does not, and no test of that behaviour ran
against both:

- The memory event store accepted a duplicate event ID that the unique `id`
  column rejects. HEU-791 fixed it.
- The memory tree store kept the caller's timestamps, while Postgres applied
  its own defaults. HEU-403 fixed it.

A shared body catches this drift in every behaviour it asserts, because one
assertion runs against both twins. It catches nothing in a behaviour it leaves
out. The tree store had a shared suite before HEU-403 was fixed. That suite did
not assert timestamps.

Some twins promise different things by design. The memory tree locker excludes
within one process. The Postgres one excludes across processes. For a pair
like that, the shared body covers what both twins promise. Tests that run only
against Postgres cover what the memory twin cannot promise. They are not for a
behaviour that is merely awkward to share.

The tree lockers share a body for what both twins promise. HEU-939 added it.
Every event store behaviour test runs through a shared body. HEU-941 moved the
last per-twin tests into them.

### A table of refused writes needs a control for each kind of write

A shared case that asserts only "this write fails" passes on Postgres whatever
the reason. Postgres refuses for its own reasons too. A broken seed, a slot
clash, or a row the template no longer fits all make every refusal row pass.
Nothing says so.

Give the table one control per kind of write. A control is the same write with
nothing edited. Assert that both twins accept it and that it changes state. If
the control fails, the refusal rows are not testing what they name.

HEU-844 found this in review. Its refusal table for the memory tree store had
no controls until then.

## pgconn stays in the Postgres stores

**In the `internal/networkengine` package, only a Postgres store implementation imports `pgconn`.**

A store implementation is a non-test file named `*_postgres.go`. Test files may
import it.

The rule covers this package only. Other packages use `pgconn` on purpose, such
as the CLI checking whether a failed read is safe to retry.

`TestPgconnStaysInThePostgresStores` enforces it. It parses each file's imports,
so an aliased import counts too.

## pgx sends only a nil slice as SQL NULL

An empty non-nil `[]byte` or `json.RawMessage` is sent as an empty payload, and
a `jsonb` column rejects it with `22P02 invalid input syntax for type json`.

```go
// Fails against Postgres, passes against an in-memory store.
pool.Exec(ctx, sql, id, json.RawMessage{})
```

Normalize `len(x) == 0` to nil, or refuse it, in one helper both
implementations call. Otherwise the two disagree on a value the shared suite
compares. The event store refuses an empty non-nil slice in a validator both
twins call.

## jsonb does not preserve key order

Postgres parses `jsonb` to a binary form and re-emits keys sorted by length,
then bytewise. Whitespace goes too.

```
wrote: {"v":1,"source_id":"...","level":3}
read:  {"v": 1, "level": 3, "source_id": "..."}
```

So golden fixtures pin the bytes your code hands the driver, not the bytes in
the table. **Never byte-compare a fixture against a `SELECT`.** Parse and
compare values. This also means an in-memory store returns different bytes than
Postgres for the same write — assert on parsed values in any shared suite.

Numbers survive exactly: `jsonb` stores them as `numeric`, so a decimal written
into a JSON field reads back with the same value even though the text may be
reformatted (`1e21` becomes `1000000000000000000000`).

## Go's json decoder is not Postgres's jsonb parser

These divergences are known. None is theoretical. All were reproduced.

| Input | Go | Postgres |
|---|---|---|
| `\u0000` escape in a string | accepts | rejects — text cannot hold NUL |
| unpaired surrogate (`\ud800`) | accepts, substitutes U+FFFD | rejects |
| raw invalid UTF-8 byte | accepts, substitutes U+FFFD | rejects at the encoding layer |
| nesting past 10000 levels | `json.Valid` **rejects** | accepts, up to its stack depth limit (HEU-1149) |
| number beyond float64 (`1e400`) | **rejects** | accepts as `numeric` |
| number outside `numeric` range (`1e131072`) | accepts | rejects with 22003 |
| array of more than 2^24 elements (33,554,435 bytes) | accepts | rejects with XX000. Both twins now refuse it first (MLM-1221) |

The depth row and the float64 row reverse: Go is stricter. Fix the float64
row with `json.Decoder` + `UseNumber()`, which keeps the literal text instead of
parsing to float64. `json.SyntaxError.Offset` is a count, not a byte index. On
go1.27 its meaning varies by error, and it is 0 for `5.`.
Catch raw invalid UTF-8 with `utf8.Valid`. The event store's validator refuses
both escape-sequence cases without reimplementing jsonb's parser. It scans a
value's escapes once `json.Valid` passes it. It also refuses a number outside
`numeric` range. See the next section.

Readback is equal as JSON, not as bytes. The memory event store returns the
bytes it was given. Postgres returns normalized jsonb. A shared-suite case
pins JSON equality on both twins. Decided for MLM-1147 on 2026-12-03.

The depth row is the contract, not a gap to close. Both event store twins
refuse a Payload or Metadata nested past 10000 levels, because `json.Valid`
does. Postgres stores deeper nesting until it hits a limit that moves with the
server's `max_stack_depth` setting, so no fixed number mirrors it. A refusal at
a fixed depth in Go is more predictable, so the twins keep it whatever the
server allows. MLM-1149 records that ruling.

jsonb also has size limits other than number range. Both twins refuse a value
over a 32 MiB cap that sits below them. See "jsonb size limits sit above a
32 MiB cap".

`utf8.Valid` does not catch the unpaired surrogate. The escape `\ud800` is six
ASCII bytes, so the raw input is valid UTF-8. Go then decodes it to U+FFFD with
no error. Observed in HEU-594, where a structure name `"a\ud800"` decoded to
`"a�"` and passed a `utf8.ValidString` check. HEU-594's reader refuses it
by checking the decoded name for U+FFFD, which also refuses a U+FFFD the input
spelled out directly.

Go's decoder also keeps the last of two repeated member names and reports no
error. Decoding `{"left":9,"left":1,"right":1}` into a map gave `left` 1.
Observed in Go's decoder in HEU-594. jsonb also keeps the last one. In
HEU-1112, a stored `{"a":1,"a":2}` read back as `{"a": 2}`. HEU-594's reader
refuses a repeated name by walking the object with `Token()` and checking each
name before decoding its value.

A value Go writes is not always a value Go can read back. `dec.Parse` refuses
canonical text over 64 bytes, and `dec.Amount.UnmarshalJSON` goes through it.
An amount built by arithmetic has no such cap, so it marshals fine. Observed in
HEU-594: `decimal.New(1, 64)` marshalled to 65 bytes, and reading it back failed
with `decimal text is 65 bytes long; the limit is 64`. HEU-594's builder now
runs the same `dec.Parse` on each amount before it writes.

## jsonb numbers must fit Postgres `numeric`

jsonb stores each number as `numeric`. Postgres refuses a number outside
`numeric`'s input limits with SQLSTATE 22003. The event store's validator
refuses the same numbers first. Both twins then agree.

| Postgres refuses a JSON number when | Stored | Refused |
|---|---|---|
| the exponent's absolute value is over 1073741823 | `0e1073741823` | `0e1073741824` |
| its scale is over 16383 | `1e-16383` | `1e-16384`, `1.5e-16383` |
| it is nonzero and its first significant digit is in a place above 10^131071 | `9.999e131071` | `10e131071` |

Scale is the count of digits written after the decimal point, minus the
exponent, floored at 0. Trailing zeros count. The number zero is checked too.
`0e-16384` is refused.

The checks read the literal text with integer arithmetic. `1e131071` is past
float64. An exponent can have any number of digits.

Measured on 2026-12-03 for MLM-1146. Postgres 16.14 gave the expected answer
for 444 of 444 literals. The `postgres:16-alpine` image pulled that version
that day. 14.25, 15.20 and 17.12 were checked by hand at the boundaries. 14 and 15 refuse `0e1073741823`,
which 16 and 17 store. The validator matches 16. A 14 or 15 server refuses that
one zero itself.

## jsonb size limits sit above a 32 MiB cap

Both event store twins refuse a Payload or Metadata over 33,554,432 bytes,
which is 2^25. The refusal wraps `ErrInvalidEvent`. The cap counts the raw
bytes the caller passes, quotes and whitespace included. It does not count the
bytes on the wire.

This is a compatibility cap, not a product rule about event size. It sits below
every jsonb size refusal on store, so the twins agree on what Append stores.
They do not agree on what reads return. See Not covered.
Changing it means redoing the bound in this section. Decided for MLM-1221 on
2026-12-03.

### Where Postgres refuses a jsonb value for size

Sources: `jsonb.c`, `jsonb_util.c` and `stringinfo.c` on `REL_16_STABLE`.

| Refusal | Kind | SQLSTATE | Fewest raw bytes to reach it | Source |
|---|---|---|---|---|
| A container whose checked bytes are over 268,435,455 | fixed limit | 54000 | at least 35,791,395 | the bound below |
| A scalar root over 268,435,455 checked bytes | fixed limit | 54000 | over 268 MB | the scalar-root table below |
| A decoded string over 268,435,455 bytes | fixed limit | 54000 | over 268 MB | `checkStringLen` in `jsonb.c` |
| An array of more than 2^24 elements | allocator boundary on a 64-bit build | XX000 | 33,554,435 | measured boundary, 16.14 |
| An object of more than 2^23 pairs, duplicate keys counted | allocator boundary on a 64-bit build | XX000 | about 41.9 MB | measured boundary, 16.14 |
| A conversion or lexer buffer past 1 GiB minus 1 | allocator | 54000 | far over the cap | `enlargeStringInfo` in `stringinfo.c` |
| Input over 1 GB | allocator or protocol | not measured | over 1 GB | `stringinfo.c` |

Checked bytes are what the second container check below sums. Measured on
16.14: the container, array and object rows. From the source only: the
scalar-root, decoded-string, buffer and 1 GB rows.

The fixed limits:

- `checkStringLen` refuses a decoded string over 268,435,455 bytes.
- `convertJsonbArray` and `convertJsonbObject` check each container twice
  against 268,435,455 bytes. The first check sums the children's data lengths.
  The second check sums the container's pad, its 4-byte header, its 4-byte
  JEntries and its children's data. It always binds.
- The limit is per container, not per document.

The allocator boundaries:

- While parsing, each open container keeps its children in an array that
  doubles when full. `repalloc` refuses a request over `MaxAllocSize`, which is
  1 GiB minus 1, with XX000.
- The array boundary was refused with
  `invalid memory alloc request size 1073741824`. That is 2^25 × 32 bytes.
- The object boundary was refused with
  `invalid memory alloc request size 1207959552`. That is 2^24 × 72 bytes.
- Those numbers match a 32-byte `JsonbValue` and a 72-byte `JsonbPair`. The
  struct sizes are inferred from them. The boundaries hold for a 64-bit build.
- These boundaries are not the `JSONB_MAX_ELEMS` and `JSONB_MAX_PAIRS` guards.
  Those guards raise 54000 at about 33.5 million elements and 14.9 million
  pairs. The doubling fails first.
- The conversion buffer and the lexer's string buffer grow through
  `enlargeStringInfo`. It refuses only past `MaxAllocSize`. At the cap, the
  binary form is at most about 252 MB.

Duplicate keys:

- Duplicate keys count toward the pair boundary, because it is reached while
  parsing. An object of 8,388,609 `"":0` pairs is refused, though it merges to
  one pair.
- Duplicates merge when the object closes, before conversion. So the
  268,435,455 check sees the merged object.

The binary wire format goes through `jsonb_recv`. It reads one version byte,
then parses the rest as the same text. The cap counts the caller's bytes, not
that byte.

### Why the cap sits below the 268,435,455 limit

T is a value's raw byte length. Claim: a container of t bytes of text has
checked bytes B ≤ 7 + 7.5 × (t − 1). The text includes the brackets. The proof
is by induction on nesting. The proof assumes a UTF8 database.

Charge each child its own text plus the separator after it. The last child has
no comma, so it takes the closing bracket. The opening bracket is left over. So
t = 1 + Σ t′, where t′ is each child's charged text. Whitespace only adds text.

Each child adds b bytes: its 4-byte JEntry, any pad before it, and its data.
The table shows b ≤ 7.5 × t′ for every kind of child. Sources: the layout in
"Where Postgres refuses a jsonb value for size", from `jsonb_util.c`. Numeric
sizes come from the model fit at the end of this section.

| Child | b | t′ | b / t′ |
|---|---|---|---|
| Number of one digit, `0` to `9` | at most 4 + 3 + 8 = 15 | 2 | 7.5 |
| Number of d ≥ 2 digits, short header | at most 4 + 3 + 6 + 2 × (d/4 + 2) | at least d + 1 | at most 6, at d = 2 |
| Number with a long header | at most 4 + 3 + 8 + 2 × (d/4 + 2) | at least d + 5, or d + 1 with d ≥ 64 | at most 3.25 |
| String of decoded length L | 4 + L | at least L + 3 | at most 4/3 |
| `true`, `false`, `null` | 4 | at least 5 | 0.8 |
| Container of text t_c | 4 + B_c ≤ 11 + 7.5 × (t_c − 1) | t_c + 1 | at most 7.5 |
| Object pair, key text k, value text v | 4 + (k − 2) + the value's b | k + 1 + v + 1 | at most 7.5 |

- A numeric is 4 bytes of varlena header, 2 or 4 bytes of numeric header, and
  2 bytes per base-10000 digit group. Source: the model fit below. A run of d
  digits spans at most d/4 + 2 groups, and one digit spans one. `0` is 6 bytes.
  `1` to `9` are 8.
- A long header needs a weight past 63 groups or a scale past 63. That takes a
  negative exponent of at least 64, a positive one of at least 256, or at least
  64 fraction digits. The exponent routes give t′ ≥ d + 5. The digit routes
  need d ≥ 64 and give t′ ≥ d + 1.
- The pad before a numeric or a container is at most 3, at any position. So the
  key order after sorting does not matter.
- A container child uses the claim for its own text. The step
  11 + 7.5 × (t_c − 1) ≤ 7.5 × (t_c + 1) holds.
- A key's decoded bytes are at most its text minus the quotes. The value's b
  includes its own JEntry and is at most 7.5 × (v + 1), counting its comma.
  The step is 4 + (k − 2) + 7.5 × (v + 1) ≤ 7.5 × (k + v + 2). It holds for
  any k ≥ 2.
- Merging duplicates removes pairs and their bytes. Text stays the same.
- An empty container is the base case: B ≤ 3 + 4 = 7 and t = 2.

So B ≤ 3 + 4 + Σ b ≤ 7 + 7.5 × Σ t′ = 7 + 7.5 × (t − 1). A container's text
is at most T. Reaching 268,435,455 needs t ≥ 35,791,395, which is over the cap.

A scalar root is stored as a one-element array, per `jsonb_util.c`. Its
checked bytes are a 4-byte header, one 4-byte JEntry and the scalar's data,
with no pad. The bound above does not cover it, since `1` is 1 byte of text and
16 bytes stored. It stays far below the limit at the cap.

| Scalar root | Checked bytes | At T = 33,554,432 |
|---|---|---|
| Number of d digits | at most 8 + 8 + 2 × (d/4 + 2) ≤ T/2 + 20 | about 16.8 MB |
| String of decoded length L ≤ T − 2 | 8 + L ≤ T + 6 | 33,554,438 bytes |
| `true`, `false`, `null` | 8 | 8 bytes |

The numeric sizes come from a model of the Postgres 16 layout. The model
matched `pg_column_size(expr::jsonb)` on 3,262 of 3,262 documents on 16.14,
with 946 distinct sizes. The measured worst ratio is 6.0, for an array of
one-digit numbers. The bound uses a pad of 3 that a run of numbers never gets.

### Measured

Measured on 2026-12-03 for MLM-1221, on Postgres 16.14 from
`postgres:16-alpine`.

| Value | Raw bytes | Result |
|---|---|---|
| Array of 16,777,216 zeros | 33,554,433 | stored, 201,326,598 bytes |
| Array of 16,777,217 zeros | 33,554,435 | XX000, `invalid memory alloc request size 1073741824` |
| Object of 8,388,608 `"":0` pairs | 41,943,041 | stored, 22 bytes after the merge |
| Object of 8,388,609 `"":0` pairs | 41,943,046 | XX000, `invalid memory alloc request size 1207959552` |
| `[[16,777,216 zeros],[5,592,403 zeros]]` | 44,739,243 | stored, 268,435,450 bytes |
| `[[16,777,216 zeros],[5,592,404 zeros]]` | 44,739,245 | 54000, `total size of jsonb array elements exceeds the maximum of 268435455 bytes` |
| `{"a":[16,777,216 zeros],"a":[5,592,404 zeros]}` | 44,739,253 | stored, 67,108,870 bytes |

- The two arrays at 2^24 gave the same results on 15.20 and 17.12. No other
  row was checked on 15 or 17.
- An array of zeros costs 12 stored bytes per element, the same as `1` to `9`.
  A `0` is a 6-byte numeric plus 2 bytes of pad. A `1` is 8 bytes with no pad.
- A shared-suite case pins the cap on both twins, at the cap and one byte over
  it. A Postgres-only test stores 16,777,215 zeros and one space. That is
  exactly 33,554,432 bytes. The test runs against whatever image CI pulls.

### Not covered

MLM-1221 left these unchecked:

- Values over 32 MiB that Postgres would store. Both twins refuse them.
- A large batch of 32 MiB events in one transaction. On 2026-12-03 the Postgres
  event store sent one INSERT per event, in one transaction. Each INSERT's
  parameters travel in their own Bind message. So the 1 GB limit applies per
  event. One event carries at most 2 × 32 MiB. A batch of many such events was
  not measured.
- Output growth on read. MLM-1227 now covers it. See "Reads print every digit
  of a number".
- jsonb built inside Postgres, such as by SQL functions. The cap covers raw
  JSON text through Append.
- A build other than 64-bit. The allocator boundaries move with the struct
  sizes.
- A product size cap for events. Michael decided on 2026-12-03 to leave it, and
  to revisit when a second producer appears.

## Reads print every digit of a number

Postgres prints a jsonb number in plain decimal form when it reads one back. It
writes every digit. `1e131071` is 8 bytes in and 131,072 bytes out. A row
that prints past about 1 GiB fails with SQLSTATE 54000, `out of memory`.
Payload and Metadata count together. The row was stored without complaint.
Every read whose result includes it fails. The event store is append-only, so
nothing removes the row through the store.

Both event store twins refuse an event whose numbers take more than 67,108,864
bytes written as plain decimals, Payload and Metadata together. That is the two
32 MiB field caps added together. The refusal wraps `ErrInvalidEvent`. The
validator counts each number from its literal text:

- 1 byte for a minus sign, when the number is nonzero. Postgres prints `-0` as
  `0`.
- The digits before the point. That is the place of the first significant digit
  plus 1, or 1 when the number is zero or below 1.
- The point and the digits after it, when the scale is above 0. Scale is
  defined in "jsonb numbers must fit Postgres `numeric`".

A Postgres-only test compares the count against `octet_length` of the printed
text. It checks each storable number in the shared suite. It also checks short
literals such as `-0.0`, `1.000e2` and `5e-324`.

Decided for MLM-1227 on 2026-12-04.

### Measured

Measured on 2026-12-04 for MLM-1227, on Postgres 16 from `postgres:16-alpine`.

| Value | Raw bytes | Result |
|---|---|---|
| Array of 8,191 × `1e131071` | 73,720 | reads, prints 1,073,627,134 bytes |
| Array of 8,192 × `1e131071` | 73,729 | ReadStream and ReadLastEvent fail with 54000 |
| 4,000 × `1e131071` in Payload and 4,000 in Metadata | 72,002 | reads |
| 4,900 × `1e131071` in Payload and 4,900 in Metadata | 88,202 | fails with 54000, though each field alone reads |
| Two events of 6,000 × `1e131071` in one stream | 54,001 each | ReadStream reads both |

- The limit is per row. Payload and Metadata share it. Separate rows do not add
  up.
- A category read fails when its range includes the bad row. ReadCategory from
  position 0 failed with 54000, and returned none of the category's other
  events, including events in other streams.
- No cast reads the bad row. `payload::text`, `payload::json`,
  `octet_length(payload::text)` and the column in binary result format all
  failed with 54000. They all go through the same printer.
- `ALTER COLUMN payload TYPE json USING payload::json` failed with 54000 on a
  table holding the bad row.

Text other than numbers grows far less. Each value below went into both
Payload and Metadata of one event, and that event read back.

| Value | Raw bytes | Printed bytes | Ratio |
|---|---|---|---|
| `[0,0,...]`, 16,777,215 zeros | 33,554,431 | 50,331,645 | 1.500 |
| `[[],[],...]` | 33,554,431 | 44,739,240 | 1.333 |
| `[{},{},...]` | 33,554,431 | 44,739,240 | 1.333 |
| `["","",...]` | 33,554,431 | 44,739,240 | 1.333 |
| `{"k":0,...}` with unique keys | 33,057,767 | 40,457,766 | 1.224 |

At the limit, an event's numbers print 64 MiB. Its other text prints about
1.5 × 64 MiB at the worst ratio measured. That is far under 1 GiB.

## `json.Decoder.More()` is not a trailing-data check

`More` exists for streaming the elements of a container, so it returns false on
`]` and `}`. At top level that means `{}}` and `{}]` read as clean
end-of-input, while `json.Unmarshal` rejects both.

```go
// Wrong — accepts `{}}`.
if d.More() { return errTrailing }

// Right.
if _, err := d.Token(); err != io.EOF { return errTrailing }
```

## A type's own UnmarshalJSON turns off strict decoding

MLM-1371, 2026-12-28.

Go's `DisallowUnknownFields` does not reach a type that has its own
`UnmarshalJSON`. A misspelled key is then ignored with no error. Each such
method needs its own strict decoder. On MLM-1371, a misspelled `CustomerID`
changed whose order it was.

## NUMERIC accepts Infinity since Postgres 14

`CHECK (col <> 'NaN'::numeric)` does not make a column finite. `Infinity`,
`-Infinity`, and `+Inf` all insert. The store writes exact decimal text, which
cannot hold them, but manual SQL can.

```sql
CHECK (col > '-Infinity'::numeric AND col < 'Infinity'::numeric)
```

That covers NaN too, since NaN sorts above Infinity in `numeric` ordering. Note
the `'Infinity'::numeric` literal requires Postgres 14 or newer.

`strconv.ParseFloat` accepts `"NaN"` and `"Infinity"` on the way back, so guard
the read as well as the write.

## A constraint violation inside a transaction aborts it

After a `23505`, the transaction is in an aborted state and the next statement
fails with `25P02 current transaction is aborted`. So this does not work:

```go
tx.Begin()
tx.Exec(insert)          // 23505
tx.QueryRow(findWinner)  // 25P02 — cannot answer
```

Run a conflict-detecting insert on the pool, where each statement is its own
transaction and the follow-up lookup runs clean. Inside a transaction you need
`ON CONFLICT DO NOTHING` or a SAVEPOINT instead.

Detect the specific conflict on SQLSTATE `23505` and
`pgconn.PgError.ConstraintName` together. Neither is enough alone.

- `23505` covers every unique violation on the table, including the primary key.
- Other errors can name the constraint too. An index that refuses a value over
  its size limit can return `54000` with the same constraint name. Read as a lost
  race, that error made an append retry until its context ended (MLM-1321).

## Typed-error contracts can depend on the isolation level

Under READ COMMITTED, a `SELECT ... FOR UPDATE` that loses a race re-reads the
row after the winner commits (EvalPlanQual) and sees the new state. Under
REPEATABLE READ the same statement raises `40001 could not serialize access`.

If your typed error comes from inspecting that re-read, the contract silently
depends on the session default. Pin it:

```go
tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
```

Otherwise someone hardening the production pool to REPEATABLE READ breaks the
error contract with every test still green.

The event store's Append maps a lost race only from a `23505` that names
`events_stream_version_key`. That covers its `ConcurrencyError` for a versioned
append and its retry at expected version -1. Under SERIALIZABLE, a lost race can
come back as `40001` instead. Neither path catches it. Reasoned from Postgres's
serializable checks, not run. MLM-1046, 2026-12-01.

Append also matches a `23505` that names `events_id_key`. For a repeated event
ID it returns a `DuplicateEventIDError` (MLM-1312).

## A row that stops matching drops out of a queued FOR UPDATE

MLM-774, 2026-12-24. Measured on Postgres 16, under READ COMMITTED.

`SELECT ... WHERE ended_at IS NULL FOR UPDATE` waits when another transaction
holds the row. If that transaction sets `ended_at` and commits, the waiting
statement checks its condition again and skips the row. It does not look for the
row that took its place. It returns nothing, as if the row had never been there.

`ReplaceLink` met this. The second of two callers got no active link. One did
exist. Queue on a row that keeps matching. Then read the active row in a second
statement. That statement sees what the first caller committed. Pin READ
COMMITTED for both. Under REPEATABLE READ the waiting statement raises `40001`.

## Lock a key that has no row yet

MLM-774, 2026-12-24.

`FOR UPDATE` cannot lock a row that does not exist. Two callers can both see
that a period has no run. `lockPeriod` closes that gap. It takes
`pg_advisory_xact_lock(namespace, key)`. Call it before you read the period's
runs. The lock ends with the transaction. `ReplaceRun` has to read the old run's
`period_id` first. That value never changes.

- Give each kind of lock its own namespace, so that it waits only for its own
  kind.
- The key is a 32-bit hash. Two periods can share one. Then they wait for each
  other and nothing else happens.
- Pin READ COMMITTED. Under REPEATABLE READ the statement that waits for the lock
  also fixes the snapshot. The next read would miss what the first caller
  committed.
- Take the advisory lock before any row lock. A caller that takes them in the other
  order can deadlock with this one.

## A test of an isolation pin needs a pool that defaults to the other level

HEU-1113, 2026-11-25.

The test pool defaults to READ COMMITTED. A test on that pool cannot see a
`pgx.ReadCommitted` pin, because removing the pin leaves the isolation level
the same. On HEU-1113 the existing race test passed with the pin removed.

Build a second pool whose sessions default to REPEATABLE READ. Then prove the
default took before relying on it:

```go
cfg.ConnConfig.RuntimeParams["default_transaction_isolation"] = "repeatable read"
```

- Assert `SHOW default_transaction_isolation` reads `repeatable read`.
- Begin a transaction with no options and assert `SHOW transaction_isolation`
  reads the same.

Without both checks, a misbuilt pool runs READ COMMITTED and the test passes
whether or not the pin is there.

Under REPEATABLE READ, a `FOR UPDATE` queued behind a transaction that only
locked the row does not raise `40001`. One queued behind a transaction that
updated the row does. Measured on HEU-1113 with Postgres 16. So the race needs
an updater ahead of the transaction under test, not just a locker.

## Force a unique-violation race with an uncommitted blocker row

HEU-1113, 2026-11-25.

Starting two inserts of one key together does not make them race on the
constraint. If the first commits before the second runs its pre-check, the
second fails there and never reaches the constraint. A test built that way can
pass with the constraint branch deleted.

To force both past the pre-check:

1. A blocker transaction inserts a row with the contested key and does not
   commit.
2. Start the inserts. Neither can see the uncommitted row, so both pass a
   `MAX` or existence pre-check. Both then wait on the unique index behind the
   blocker.
3. Wait until Postgres shows both waiting. Give the store under test its own
   pool with a unique `application_name`. Then poll `pg_stat_activity` for that
   name with `wait_event_type = 'Lock'`.
4. Roll the blocker back. One insert commits. The other gets `23505` on the
   constraint.

Roll the blocker back to race two inserts. A committed blocker row keeps the
key, so an insert waiting on it gets `23505`. MLM-1164 ran that case with one
waiting insert, 2026-12-01.

## pgx closes a connection itself when a read fails

HEU-1113, 2026-11-25. Read in pgx v5.9.2. Check again after upgrading.

pgconn closes the connection on its own in two cases:

- A receive error that is not a timeout. `PgConn.peekMessage` calls
  `asyncClose`.
- A FATAL `ErrorResponse`. `PgConn.receiveMessage` closes the connection when
  `OnPgError` returns false. The default `OnPgError`, set in
  `ParseConfigWithOptions`, returns false for FATAL.

A backend ended by `pg_terminate_backend` reaches the client as one of these.
So an explicit `Close` after a failed query on that path leaves nothing a test
can observe. On HEU-1113, deleting the locker's `closeLockConn` there failed no
test.

A non-FATAL `ErrorResponse` leaves the connection open. On that path an
explicit `Close` is the only one.

Use `pg_terminate_backend(pid, 5000)` in tests. The one-argument form returns
once the signal is sent, not once the backend has gone.

## Two separate reads can straddle another writer's commit

Two queries on the pool, with no transaction or lock around them, each see the
latest commit at the moment they run. A commit can land between them. The second
read then disagrees with the first, and code that combines the two answers can
draw a conclusion neither read supports.

When the second read carries this operation's own evidence, trust it over the
first. The later read saw more.

HEU-868 hit this in the removal reconcile, which MLM-1251 later removed. The
stamp read found nothing. Another writer then projected the same removal. The
user read returned a tombstone stamped by this event. The reconcile refused the
event with a message naming it twice. The fix let it converge when the user
read's tombstone carried this event's stamp.

## `now()` is the transaction timestamp

`now()` is `transaction_timestamp()`, captured at `BEGIN` — before the
statement can block on a row lock. Behind a held lock it can be seconds early,
and a column default of `now()` has the same problem.

For an audit column, use `clock_timestamp()`. Measured on HEU-555: a
replacement run's `started_at` landed 1.95s *before* the run it superseded was
voided, making the lifecycle read backwards.

Don't use the column to find rows saved since a read. The next entry says why.

One exception, decided on HEU-849: `tree_nodes` keeps `DEFAULT now()` on its
audit columns at insert. The cost is that an inserted row's stamps can predate a
removal that committed before it. Binding one `clock_timestamp()` reading to
both columns would fix that and keep `created_at` equal to `updated_at`. HEU-849
left that out of scope. Revisit it before anything orders rows by these columns.

A memory twin of a `now()` default takes one clock reading per transaction, not
one per row. Every row a Postgres transaction inserts carries the same instant.
A twin that reads the clock per row passes every single-row test and disagrees
on the first batch. A twin with a multi-row write needs a shared-suite case that
writes two rows in one call. Found on HEU-403, where the tree store's memory
batch insert stamped each row separately. That batch insert has since been
removed.

A write that stamps audit columns across several statements reads
`clock_timestamp()` once and binds it to each one. Calling it inline gives every
statement its own reading. A memory twin that reads the clock once then
disagrees with Postgres on whether those rows share an instant. Found on
HEU-849.

## A row's `clock_timestamp()` is not its commit time

MLM-1371, 2026-12-28.

`clock_timestamp()` is still the right default for an audit column, as the
entry above says. But it is set before other transactions can read the row. So
a read can miss a row whose stamp is earlier than that read. A search for rows
stamped after the read misses it too. Found on `orders.saved_at`.

## A same-period foreign key is expressible

"This column must reference a row sharing my `period_id`" looks like it needs a
trigger. It does not:

```sql
UNIQUE (id, period_id),
FOREIGN KEY (other_id, period_id) REFERENCES t (id, period_id)
```

The extra `UNIQUE` is redundant with the primary key on its own — that is the
point, it gives the pair something to reference. Since `id` is the PK, exactly
one row has that id, so requiring the pair to exist forces its `period_id` to
match the referencing row's.

## Chunking a set-based UPDATE breaks its duplicate check

One `UPDATE ... FROM unnest` updates a row once, however often the list names
it. So a duplicate makes the row count fall short, and the write fails.

Split the list into chunks and the check is gone. A duplicate in two chunks
updates the row once in each. The summed counts then match the list length.

Count the distinct ids the statements return with `RETURNING` instead. A
duplicate then leaves the distinct set one short, wherever its entries land.

Found on HEU-1042, 2026-11-17. At a chunk size of 1, a list naming one user twice
puts each entry in its own chunk. Each chunk updates the row. The summed counts
make 2 against a length of 2. The distinct `RETURNING` set holds 1. Put a case
with the duplicate on either side of a chunk boundary in the shared suite.

## Sampling live-heap peak measures GC pacing, not your code

Polling `/memory/classes/heap/objects:bytes` during an operation, even against
a post-fixture baseline, reports roughly `liveHeap × GOGC/100`. The collector
lets the heap grow that far before running, so the number tracks the *caller's*
data and barely moves when the operation's allocation changes.

Measured: varying allocation volume 15x moved the figure under 3%; varying
`GOGC` moved it proportionally (50 → 48 MB, 100 → 94 MB, 400 → 366 MB).

To measure what an operation actually holds, suppress pacing for the duration
(`debug.SetGCPercent(1)`). Wall clock is then meaningless — near-continuous GC
inflates it several-fold — so time and live heap cannot be measured in one
pass. For allocation *volume*, `runtime.MemStats.TotalAlloc` is deterministic
and needs no sampling.

## Give both arms of a timing comparison the same warm-up

A statement that runs before a timed call warms the pages it touches. If only
one arm of a comparison runs it, that arm starts with a warmer cache.

Measured on HEU-1042, 2026-11-17, on a 600,000-node matrix:

- An EXPLAIN replay over every relocated row ran before the unsplit arm only.
  Chunked relocation then measured 18% slower.
- With both arms replaying the same first 25,000 rows, every chunked sample beat
  every unsplit sample.

To separate cache state from the cost under test, time each pass in a
rolled-back transaction. Run `VACUUM` before each pass, and run the sizes twice
in mirrored order.

## Time the disk during a timing run

A slow disk can push a Postgres write over its limit while the code is
unchanged. Run a small synced-write probe beside the timed test, on the same
disk, and save its output with the timings. A probe run afterwards cannot show
what the disk did during the test.

## TEXT cannot store a NUL byte

Postgres rejects it with `invalid byte sequence for encoding "UTF8": 0x00`, as
it does any invalid UTF-8. If a string reaching a `TEXT` column comes from
config or user input, validate it in Go — otherwise an in-memory store accepts
a value the real one cannot write.

```go
if !utf8.ValidString(s) || strings.ContainsRune(s, 0) { ... }
```

## A NOT NULL column does not make a branch unreachable

`TreeStore` has two implementations. Postgres carries the constraint. The
in-memory one does not.

HEU-562 deleted a guard on an empty `user_id` in the tree loader, reasoning that
the column is `UUID NOT NULL` so no row can hold one. That reasoning checked one
implementation. The in-memory store has no such constraint, `validateNodes`
did not check at the time, and HEU-565 already records an empty user ID
reaching the engine on the success path. The guard went back in, with a test
that failed before the fix.

**A column definition is evidence about one implementation, not about the
program.**

Before removing a guard on the strength of a constraint, check the other store,
the validation layer, and any path that builds the struct directly.

This is the same seam as "TEXT cannot store a NUL byte" above, approached from
the other side. That entry is about writing a value Postgres will reject. This
one is about trusting Postgres to have rejected it already.

## A plain pgx connection rejects pool-only URL settings

`pgx.ConnectConfig` passes every URL setting it does not know to the server as a runtime parameter. Pool settings such as `pool_max_conns` are among them, and Postgres refuses them with `unrecognized configuration parameter`.

A dedicated connection built from a pool's URL has to strip them first. Parse the URL with `pgxpool.ParseConfig`, then connect with its `ConnConfig`. `PostgresTreeLocker` does this, and a URL carrying `pool_max_conns=1` pins it (HEU-301).

## The two Postgres drivers read the URL differently

Read in lib/pq v1.10.9 and pgx v5.9.2. Check again after upgrading either one.

`migrate` reaches Postgres through golang-migrate and lib/pq. The `tree` and
`events` commands use pgx. One URL can mean different things to each.

- `connect_timeout=0`: lib/pq treats only the exact string `0` as no
  timeout. It reads `00` as a 0-second deadline. pgx treats any value that
  parses to 0 as no timeout.
- An empty `connect_timeout=`: lib/pq drops it and falls back to
  `PGCONNECT_TIMEOUT`. pgx fails to parse the URL.
- `PGCONNECT_TIMEOUT`: Both read it. A URL value overrides it in both.
- Services: pgx reads a `service` key and `PGSERVICE`. A service file
  overrides the environment but not the URL. lib/pq does not look up a `service`
  key. It sends it to the server as a startup parameter. It panics when `PGSERVICE` or `PGSERVICEFILE` exists, even empty (HEU-862).
- Deadlines: lib/pq's connect deadline covers the dial and startup only.
  pgx resolves host names before its per-address timeout starts.
- Errors that quote the URL: Go's `*url.Error` quotes the raw URL, password
  included. pgx's `ParseConfigError` masks only a password in the userinfo, not
  one in `?password=` (HEU-867).

## A finalizer can close what a test expects the code to close

A `pgx.Conn` that nothing references can be closed by the garbage collector's finalizer. A test that counts open sessions after the code should have closed one can then pass with the explicit `Close` deleted.

Turn the collector off for the length of the test:

```go
defer debug.SetGCPercent(debug.SetGCPercent(-1))
```

Then confirm with a mutation that deleting the `Close` fails the test (HEU-301).

## The test count in networkengine depends on the machine

Sites in `internal/networkengine` skip when no Postgres container is running.
They cover the store pairs, commission schema and amounts, qualification
history, and tree persistence. Several sit in shared helpers rather than in the
tests themselves. One site can skip many tests.

Without the container the package passes with all of them skipped. It prints
`ok` either way.

The container is not the only gate. The Rust worker binary at
`engine/target/debug/network-engine-worker` is a second one. The tree
persistence integration tests are among the sites that gate on it. A run with
the container up and the worker unbuilt still skips and still prints `ok`. Build
it with `cargo build --workspace` in `engine/`.

A missing binary skips only outside CI. With `CI` set it fails instead
(HEU-660). A green CI run says nothing about whether your own run covered those
tests. A binary older than its sources fails either way (HEU-615). The same is
true for any stat error other than "not found".

**Report the package as ok with zero failures, how many skipped, and which
gates were open.**

A bare pass count is true on every machine and means something different on
each. A bare skip count is now ambiguous too. The two gates cover overlapping sets.
The same total can come from either. Naming the gates is
what tells a reader which run they are looking at.

Say which unit the number is in. Verbose output prints a line per level. A
parent and its subtests each contribute. A count of skip lines is not a count of
tests.

```
go test ./internal/networkengine/ -v -count=1 2>&1 | grep -cE '^ *--- SKIP'
```

## lib/pq v1.10.9 stops honouring ctx after the dial

A cancelled ctx ends a dial. On an open connection, lib/pq answers a cancelled
ctx by sending a cancel request. It does not unblock the read the query is
waiting on.

A link that goes silent without a FIN or an RST shows the gap. The query blocks
on the read until TCP gives up. That takes minutes. On HEU-855 a proxy stopped
forwarding. A lock poll was still blocked 15s after its ctx ended.

Run a wait that must end on a signal in a goroutine. Return when ctx ends and
leave the goroutine behind. Whoever receives its result closes the connection.
That way it is closed exactly once.

## golang-migrate v4.19.1 talks to Postgres on context.Background

The Postgres driver's `Lock`, `Run` and `SetVersion` ignore any ctx you hold.
`Lock` is a blocking `pg_advisory_lock` with no bound of its own.

- `postgres.WithConnection` runs `ensureVersionTable`. That call takes the lock.
  So opening the driver waits behind any client holding golang-migrate's lock.
- `Migrate.GracefulStop` races. `go test -race` reported a write in
  `runMigrations` against a read in `readUp`. Call `Steps(1)` in a loop and
  check ctx between calls instead.

## A killed client's statement commits unless the server checks

Postgres does not notice a closed client connection while a statement runs. A
SIGKILLed client's migration file ran to completion and committed on Postgres
16.

`client_connection_check_interval` makes the server check. With it set, the file
rolled back within about a second of the kill. Pass it as `-c` in the
connection's `options`. Postgres 13 refuses the parameter at startup. It needs
Postgres 14 or later.

## Go's uuid.Parse is not Postgres's uuid input

HEU-931, 2026-10-17.

A memory twin that canonicalises ids with `uuid.Parse` agrees with Postgres on
the canonical form and on uppercase. It disagrees on other spellings. Postgres
reads a hyphen after any group of four hex digits, and braces around 32 bare hex
digits, as a UUID. `uuid.Parse` refuses both. `uuid.Parse` accepts a
`urn:uuid:` prefix, and a 38-character value whose first and last characters are
not braces. Postgres refuses both with SQLSTATE 22P02.

Use `platform.CanonicalUUID` instead. It accepts the spellings Postgres's uuid
input accepts and returns the canonical form. The memory event store and the
memory tree store both call it (HEU-944). The memory tree store's
`ProjectInsert`, `ProjectChange` and `ProjectRejection`
refuse an id it rejects, as Postgres does. Its reads pass a rejected id through
unchanged (HEU-1018).

## The test database collates in byte order

HEU-938, 2026-10-17.

The Postgres the suites run against is `postgres:16-alpine`, built on musl. Its
default collation is `en_US.utf8`, and on musl that compares text in byte order,
the same as Go. A linguistic collation does not. Under ICU's `en-US-x-icu`,
`'2026-a' < '2026-B'` is true, and in Go it is false. So a test of ordering or
range filtering on a text column passes against both twins in CI, whatever the
production server's collation does. Declare the collation on the column when
byte order matters. HEU-947 declares `COLLATE "C"` on
`qualification_history.period_id`.

## Prove a column's collation from the catalog

HEU-947, 2026-11-10.

An ordering test cannot prove a collation pin on the test database. Its default
already compares text in byte order. Read the collation instead.
`pg_attribute.attcollation` gives the column's. `pg_index.indcollation` gives
the collation of each index key. It is indexed by key position. Unnest it beside
`indkey` and match on `attnum`.
Changing only the collation of a text column rebuilt both indexes on
`qualification_history.period_id`. It did not rewrite the table. The change had
no type change and no `USING`. Measured on Postgres 16: the table's relfilenode was
unchanged and both index relfilenodes changed. A type change or a `USING` clause
can rewrite the table. A column with an implicit non-default collation compares
with a default-collation column or a literal without error. The non-default
collation wins.

## A memory twin copies pointer fields in and out

HEU-938, 2026-10-17.

A Postgres read returns values, not the pointers a caller saved. A memory twin
that stores the caller's `*string` or `*uint16`, or hands its own out on a read,
lets a later change on either side alter what the store holds. Copy each
pointed-to value on write and on every read. Pin it with a shared case that
changes the caller's variable after the save, and a returned row after the read,
through every read method.

## pgx truncates a time to the microsecond

HEU-1020, 2026-11-06.

A `time.Time` bound to a TIMESTAMPTZ parameter keeps whole microseconds. pgx
v5.9.2 floors the nanoseconds before the value is sent. The code is in
`pgtype/timestamptz.go`. It does not round. Measured on `postgres:16-alpine`
through the tree store: +501ns read back as .000000 and +999999999ns as .999999.
A memory twin mirrors this with `Truncate(time.Microsecond)`. That call also
drops the monotonic reading.

A shared case needs values at or above the half microsecond, such as +998ns and
+999ns. Values below the half, such as +400ns, give the same answer under
rounding as under truncation. So the case also passes on a twin that rounds.

## A time in a far-off year can be stored as another time

MLM-1371, 2026-12-28.

A payment time far in the future was saved as a different time with no error.
Go's largest time as the end of a range gave an empty list. Refuse years
outside 1 to 9999 before binding a time. Check the year in UTC.

## Scan a DATE as a date, not as text

MLM-1375, 2026-12-28.

`from_date::text` follows the session's `DateStyle`. March 1, 2027 came back as
`01.03.2027` under `German` and as `03-01-2027` under `Postgres, MDY`. A parser
for `YYYY-MM-DD` refuses both. It also refuses `20270-03-01`, which Postgres
stores. A history that nobody can edit could then never be read again.

Select the column and scan it into a `*time.Time`. NULL gives nil. Build the
`period.Date` from the year, month and day of that time.

**The limit is pgx's simple protocol.** It gets results as text. With a
`DateStyle` other than ISO, the scan of a DATE or a TIMESTAMPTZ then fails. It
returns an error and never a wrong date. pgx's default query mode reads both
under every style.

Measured with pgx v5.9.2 on `postgres:16-alpine`, in the default mode and the
simple protocol, under `ISO, MDY`, `German`, `SQL, DMY` and `Postgres, MDY`.

## pgx refuses an int outside int4 before sending

HEU-1020, 2026-11-06.

A Go `int` bound to an `INT` parameter or an `int[]` cast fails in pgx's encoder
when it is outside the int4 range. The statement never reaches the server. Go's
`int` is 64-bit and int4 is 32-bit. The type alone allows values the column
refuses. A memory twin refuses the same range before it writes.

## An upsert's RowsAffected says whether its WHERE let it write

HEU-914, 2026-11-09.

`INSERT ... ON CONFLICT ... DO UPDATE ... WHERE` reports one row affected when it
inserts. It reports one when the update runs. It reports zero when the WHERE
skips the update. So one statement can tell its caller whether it stored anything.
It needs no read before or after.

`PostgresSnapshotStore.Put` returns `tag.RowsAffected() == 1`. The snapshot store
suite pins all three outcomes on the Postgres twin: a first put, a higher put,
and an equal or lower put.

## An early return can skip the only check a Postgres twin makes

Some inputs reach no Go check in a Postgres twin. A SQL cast in a later
statement is what refuses them. Any early return before that statement skips
the check. The memory twin checks up front, so the twins diverge on that path
alone.

Validate in Go before any early return. Have the shared suite feed malformed
input down every return path, not only the main one.

## A btree index refuses an entry over 2704 bytes

MLM-1313, 2026-12-23. Measured on Postgres 16 with its default 8 KB page.

A btree index refuses an entry over 2704 bytes, after compression. An index on
a `TEXT` column with no length limit can therefore refuse an insert that the
table itself accepts. MLM-1313 met this with an index on a subscriber, a stream
key and a position.

A primary key and a unique constraint are indexes too. They carry the same
limit. `events_stream_version_key` is one. It refuses an event whose stream name
is too long (MLM-1321).

Index only the columns the query filters on. Test with a long random value. A
repeated character compresses. It can pass where a random value fails.
