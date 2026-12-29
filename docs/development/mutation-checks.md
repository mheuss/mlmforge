# Checking that a test can fail

A test suite that passes tells you nothing on its own. It passes against
correct code and against code whose guard you deleted, unless something proves
otherwise. The cheap proof is to break the code on purpose and watch a test go
red.

The technique is not the hard part. Running it honestly is.

## Prove the unmutated copy passes first

The four cases below ask whether the mutated run was sound. Did it compile? Did
the filter match a test? Did the anchor land? Did a checkout eat uncommitted
work? None of them asks whether the *unmutated* run is sound.

If the harness cannot reproduce a clean pass on an untouched copy, every row
after that is measuring the harness. Run the suite against an unmodified copy
before any mutation. Refuse to report anything unless it comes back green with
a count.

```bash
baseline=$(run_suite_against "$unmutated_copy")
case "$baseline" in *", 0 failed"*) ;; *) echo "baseline not green"; exit 1 ;; esac
```

Keep the baseline's own denominator. Hold every later row to it. A mutation that
truncates the run and goes red otherwise reads exactly like one the whole suite
caught.

This is not hypothetical. A harness ran the copy from a directory where the code
under test could not resolve its own default paths. It reported every row as
caught. It scored a perfect run. It was testing nothing. The failing case was
the same one every time. It had nothing to do with any mutation.

A scratch copy of a Cargo crate is a common way to meet this. If a directory
above the copy holds a workspace manifest that does not list it, cargo refuses
to build the copy until `[workspace]` is appended to its own `Cargo.toml`. The
crate can also reach files outside its own directory, for
instance a data file it pulls in with `include_str!`, and the copy has none of
them until you bring them across. A copy that does not compile fails every row
the same way. Build the untouched copy and pass its tests, with a count, before
reading any mutation against it.

## The harness lies in four ways, and all four look like a clean pass

Every one of these produces zero failing tests. So does a suite that genuinely
catches nothing. Reading "0 failures" and concluding "the mutation survived" is
wrong in four of the five cases, and right only in the last.

**Run this checklist against the harness, not from memory.** Three of the four
were introduced while fixing the previous one, which is why this is a procedure
rather than four things to watch out for.

### 1. The mutation did not compile

Deleting a branch often leaves a variable unused, which Go rejects. `go test`
then emits no test lines at all, and a grep for `--- FAIL` returns zero.

Gate every run on the build, inside the harness function:

```bash
mise exec -- go build ./... || { echo BUILD_FAILED; return; }
```

Neuter a branch with `&& false` rather than deleting it, so the variables stay
used.

To replace a whole function's result, put the mutation as an early `return` at
the top of the body. The code after it becomes unreachable, and that compiles.
Deleting the body instead can orphan an import, and the build fails. That
failure reads as a harness failure, not as a caught mutation.

`go build` passing is not enough. `go test` also runs part of `go vet`,
including its printf check. Drop an argument from a `Sprintf` but keep its
verb, and `go build` exits 0 while `go test` reports `[build failed]` with no
test lines. Drop the verb with the argument. The `=== RUN` count in item 2
catches both.

### 2. The filter matched no test

Rename a function and forget the test, and `-run TestTheNewName` selects
nothing. No tests run, no failures print, every mutation reads as surviving.

Capture verbose `go test` output in `$out`. Count what ran in the same function
and refuse a result without it:

```bash
ran=$(echo "$out" | grep -cE '^=== RUN')
[ "$ran" -lt 2 ] && { echo "NO TESTS RAN"; return; }
```

Report the count beside the failures, as `2 of 27`. A baseline of `0 of 27` is
meaningful; `0 of 0` is not.

### 3. The anchor matched twice, or not at all

A replacement keyed on text can land somewhere unintended or nowhere. A
one-tab pattern also matches inside a two-tab one:

```
'\t}, reconcile)'  also matches within  '\t\t}, reconcile)'
```

Assert the match count before replacing:

```python
assert s.count(old) == 1, "count %d" % s.count(old)
```

When a fragment appears in two functions, slice to the function first and
assert within the slice.

### 4. `git checkout` reverted work that was never committed

Reverting a mutation with `git checkout -- <file>` restores the file to `HEAD`.
If that file also holds uncommitted work, the work is gone, and every later
measurement describes a tree you did not intend.

**Commit the change under test before mutating it.** Then `checkout` restores
the thing being measured rather than deleting it.

Knowing the rule is not enough. This one was written from four occurrences and
then happened a fifth time, in the session that wrote it, because an anchor
failed partway through a loop and the loop's `checkout` ran anyway. Make the
harness refuse instead:

```bash
[ -n "$(/usr/bin/git status --short -- "$FILE")" ] && { echo "UNCOMMITTED WORK IN $FILE"; return; }
```

Run it before the first mutation, not before each one: by the time a mutation
is applied the file is dirty by design.

## The cause pattern names the assertion that fails first

A count of failing tests says the mutation was caught. It does not say where. A
harness that also matches a cause pattern in the failure output can say where,
but only if the pattern can appear there.

**Name the first assertion the mutation can trip, not the one the test exists
for.** A `require` stops the test at its first failure, so every assertion below
it never runs under that mutation.

Worked case, HEU-1109. A row skipped the stream replay after a load dropped a
refused snapshot. The predicted pattern was the replay-stage error. Under the
mutation the load succeeded, so the test stopped at its exit-code check. The
replay assertion was never reached, and the pattern matched nothing. The
evidence was in that first failure's message: the load's own stdout, reporting a
loaded tree.

**Count the cause per failing test, not per line.** testify's `Equal` prints the
expected value on its `expected:` line, and can print it again in a diff. A count over the whole log lets one
failing test's two lines cover for a second test that failed for some other
reason. Attribute each match to the test whose output it
sits in, between that test's `=== RUN` and `--- FAIL` lines. That holds only while
no test in the package calls `t.Parallel()`.

That interval also assumes top-level tests. Under `-v`, a subtest's `--- FAIL`
line prints after its parent's, so the span from a subtest's `=== RUN` to its
`--- FAIL` takes in its siblings and the parent's own output. With subtests,
attribute a match printed through `t` to the nearest `=== RUN` or `=== NAME` line
above it. Go prints `=== NAME` with the parent's name when `t` output returns to
the parent after a subtest.

Output written straight to stdout, for instance with `fmt.Println`, gets no
marker. A parent's `fmt.Println` after a subtest sits under that subtest's
`=== RUN` line. Print anything a pattern has to attribute through `t.Log` or
`t.Error`.

**A check inside `require.True` leaves no expected text in the log.** It prints
"Should be true" and its message. A pattern that names the expected literal then
has nothing to match. Assert with `Regexp`, `Contains` or `Equal`, so the failure
prints what was expected.

`awk -v` reprocesses backslashes in a pattern, so write a literal parenthesis as
`[(]` rather than `\(`.

## After a fix, re-run the whole set

A fix can make a mutation survive in code it never touched. Re-running the rows
the fix was aimed at will not find it.

The mechanism is that a repair and the mutation that proved it live at different
points on the same path. Add a guard upstream. It absorbs the input that made
the downstream repair observable. The repaired line still works. No test fails.
Nothing now distinguishes it from the broken version.

Worked case. A comparison truncated a prerelease version. `1.26rc1` compared as
`26`. Deleting that truncation failed a test. That failure got it pinned. A
later fix added a check that every component parses as a number. The untruncated
value fails that check. So it skips the comparison instead of reaching it. Both
versions of the line now produce the same silent result. The truncation went
from caught to surviving without being edited. Only a full re-run showed it.

The same trigger has a second effect, on the harness rather than the code.
Reformatting the code under mutation leaves expressions matching text that has
moved. Those rows report as not applied. That is the right answer only if the harness
separates a stale match from a mutation that ran. Re-read the not-applied
rows after every edit to the code under mutation: a stale expression and a
genuinely unreachable one look identical.

A whole-file overlay mutant reverts every later commit to that file. The mutant
is a full copy of the file as it stood when the harness wrote it. Commit a fix
to the same file and the overlay replaces it with the old copy plus the
mutation. Every case the fix touched then fails for the wrong reason, and the
count reads as a catch.

Worked case, HEU-1090 on 2026-11-23. The M1 to M6 copies predated the
holding_tank fix, so every seed would have failed on the tank key.

**Regenerate a whole-file mutant after every commit to its file.**

**Re-run every row after every fix.** The cost is one suite run per mutation.
The alternative is a guard that reads as pinned and is not.

A test edit is a fix too. Cutting a table test in review triage can remove a row
that was the only other guard for a mutation. Nothing goes red when the row
goes, and the mutation still fails one test, so the set reads as pinned.

Worked case, HEU-777. A review cut `TestRunArgs_MapsAWritesOutcomeToItsExitCode`
to one row per command. That dropped its `current` row. The mutation `>=` to `>`
in `warnProjection` then failed only the place command test. The plan named two.
The batch mutation re-run found it, and the row came back.

**After trimming a test, re-run every mutation that names it.**

## A filtered reading discards the reason the count moved

A pipeline that counts result lines throws away everything else the run said.
When the count is the thing being reported, that is the one place the
explanation was.

The same suite on the same commit reported 1537 passing and 1358 passing, both
at exit 0. The difference was a container that did not start. The run said so:
it printed a line naming the missing container to stderr. An awk counting
`RUN`, `PASS`, `SKIP` and `FAIL` lines matched none of them and dropped it. The
number was published as verification. The explanation had already been
given.

**Keep the raw output. Read it whenever a figure moves.** A summary is fine
when the figure is stable and useless the moment it is not.

This is worse than a tool that says nothing. The evidence existed. The
instrument removed it. A gap in coverage leaves the diagnostic waiting to be
found. A filter destroys it in transit.

## A suite cannot tell you it is testing the wrong requirement

Tests check the code against what their author believed the requirement was.
When that belief is wrong, they pass. They keep passing. Every gate that
reads them agrees.

Nine cases on one branch asserted that a lint proceeds when an input file
cannot be read. The design said the opposite in two places: that the script
exits non-zero without linting when an input cannot be read, and that it fails
closed on any condition it cannot evaluate. The nine passed a claim check, a
per-task review, a full code review and an external reviewer.

Only an adversarial read caught it. The reason is worth keeping: the diff
was internally consistent. Code and tests agreed with each other. A reviewer
comparing them finds nothing. The disagreement was between the tests and a
requirement document neither of them cites.

**Re-read the requirement, not the diff, when a test encodes a refusal or a
skip.** A test that says a check is skipped is asserting that skipping is
correct. That is a claim about the requirement, not about the code.

## A surviving mutation is not always a defect

Sometimes the code is equivalent under the mutation and no test can tell them
apart. That is a finding about the code, not the tests. Say which it is rather
than adding a test that pins an accident.

**Probe the mutant before you call it either.** Reading the mutation is not
enough. A change that looks as if it must break an input can leave it working,
and one that looks harmless can break it. Run the mutated code on the input the
test was meant to cover, and compare its output with the unmutated code's. The
same output means the mutant is equivalent there. Different output under a test
that still passes means the test has a gap. Then check what the test actually
sends. A fixture that never reaches the mutated path makes a real difference
look like an equivalent one.

## A `\u` escape typed through a tool can land decoded

MLM-1152, 2026-11-30.

A test meant to send an escaped character can end up sending the plain one.
Typing a backslash-u escape through the Edit tool, the Write tool or a Bash
heredoc can store the decoded character instead. The test still passes, and it
pins nothing. The mutant it was written for survives.

Not every escape decodes. In a probe through Write, the escapes for
`é`, for `_` and for a valid surrogate pair landed as the characters. The NUL
escape and a lone surrogate stayed as typed. Edit and a quoted heredoc decoded
the escapes for `é` and `_` the same way.

**Build the escape at runtime.** Keep the backslash and the hex digits apart in
the source, and join them when the test runs. In Rust,
`format!("holding\\u{:04x}tank", '_' as u32)`. In Go,
`string(rune(92)) + "u005f"`. A Python script that writes a test file can use
`chr(92)`.

**Check the file after writing it.**
`perl -ne 'print "$.: $_" if /[^\x00-\x7F]/' <file>` lists the lines holding a
non-ASCII character, so it catches an escape that decoded to one. GNU
`grep -nP` with the same class does too, but not every `grep` takes `-P`. It cannot see an escape that decoded to ASCII, like the one for `_`.
`grep -n '\\u' <file>` lists every backslash-u that is still there. Compare it
with the escapes you meant to leave.

## The fixture is part of the code under test

A mutation pass aimed only at the implementation misses assertions that cannot
fail because of the data they run on:

- An assertion that an error contains `"t"` passes on any message containing
  "the" or "event".
- `strings.ToUpper` on a uuid of digits and hyphens is a no-op, so a
  case-difference case compares a value with itself.

Mutate the fixture too: make the value a row varies identical to the baseline
and check that the row goes red.

## A fixture's default value hides that value hard-coded

A test that only runs at the value a fixture helper fills in cannot catch code
that uses that value as a constant. If every event a helper builds has version
1, code that passes `1` where it should pass the event's version stays green.

Run at least one test at a value the helper does not default to. Then replace
the variable with the default constant and check that test goes red.

## A green says every assertion passed, not that any of them held its guard

A refusal test usually asserts an exit status and a substring of the message.
That pins the guard only when the substring is something that guard alone
prints.

Guards in a sequence tend to report the same fields. Delete the first one and
the input falls through to the second. It refuses for its own reason and prints
a message that satisfies the same assertion. The suite stays green and
the guard is gone.

Two guards on one branch were deletable this way, with the suite at 73 of 73.
The test named the one it meant:

```
# the guard under test
no golangci-lint on PATH; not linting
  installed  not obtained (command -v golangci-lint found nothing)

# the guard below it, reached once the first was removed
golangci-lint version command exited 127; not linting
  installed  not obtained (" version" exited 127)
```

The assertion was `rc = 1`, the text `not obtained`, and the pinned version.
All three survive the deletion. The test is named for a guard it never touched.

**Assert a phrase only the guard under test prints.** Its headline is usually
the only thing that qualifies. `not obtained` is shared; `command -v
golangci-lint found nothing` is not.

This presents as a clean pass, which is why reading the suite does not find it.
Delete the guard and read which message prints. The color will not tell you.

**Grep for the message the mutation actually produces.** In testify v1.11.1,
`assert.ErrorIs` prints two different messages. With a non-nil error that is
not in the chain it prints `Target error should be in err chain`. With a nil
error it prints `Expected error with "<target>" in chain but got nil`. A
mutation that removes a guard often makes the error nil, so a proof grep
written for the first form counts zero and reads as "not proven". HEU-784 hit
this. Check the strings again after a testify upgrade.

## A location check uses `assert.Same`, not `assert.Equal`

`assert.Equal(t, time.UTC, got.Location())` compares the two locations field by
field. A local zone named "UTC" matches it. So a time that skipped its `.UTC()`
call still passes on some machines.

It passes when the test runs with `TZ=UTC`, with `TZ` set to empty, or with no
readable `/etc/localtime`. In each case Go names the local zone "UTC".
`assert.Same` compares the pointer. Only a time converted with `.UTC()` returns
`time.UTC` itself.

Found in review for MLM-1290 on 2026-12-16. A mutant that dropped `.UTC()` from
a default drop time passed the `Equal` check under `TZ=UTC` and empty `TZ`. It
failed the `Same` check with `TZ` unset, `TZ=UTC` and empty `TZ`.

## A red says the test failed, not which line failed it

`require` and `assert` differ in one way that decides what a mutation pass
established. In testify v1.11.1 a `require` helper calls its `assert` twin and
then calls `t.FailNow()` when that returns false, which stops the test
function. An `assert` helper returns a bool and execution continues.

So a failing `require` above the assertion you are probing means your
assertion never ran. The suite still goes red, and the red is easy to credit to
the wrong line.

Two findings look identical from the outside, and they need different fixes:

- The assertion cannot fail. It ran, and it passes whatever the code does.
  Delete it or make it specific.
- The assertion was never reached. A `require` above it aborted first. The
  assertion may be fine. The test is shorter than it looks.

**Say which of the two a mutation pass established, never just "cannot fail."**

The cheap way to tell them apart is to make the assertion fail on purpose and
check that its own message is the one that prints. If a different message
prints, you have found the second case.

This is not in the numbered list above, because it does not look like a clean
pass. It looks like a catch, which is worse: a clean pass invites suspicion and
a red does not.

**Run the mutation against the committed test before you write "fails on X".**
Making a `require` non-fatal in a scratch copy shows what the assertion below it
would catch. It does not show what the committed test catches. If the claim
rests on that assertion, move it above the `require` and run again.

HEU-868 hit this twice on one branch. Both times a commit message said a
mutation failed a named assertion, and both times a reviewer showed the
committed test stopped at an earlier `require`.

## A SQL mutation that drops a bound parameter fails the statement

Mutate a statement so it no longer uses one of its `$N` parameters and Postgres
rejects the statement. Every test that runs it goes red at the `require` on its
error, and none reaches the assertion the mutation was aimed at. It reads like a
catch.

Keep every parameter referenced. To read the clock per row instead of from `$4`,
write `removed_at = clock_timestamp(), updated_at = $4`, not
`removed_at = clock_timestamp(), updated_at = clock_timestamp()`.

HEU-866's plan specified the second form. The run failed at the `require`, and
the mutation was rewritten to the first form before its result was recorded.

## A skipped test for an open bug must pass under any fix that closes it

A test that records a known bug and is skipped until a ticket fixes it has one
job. The day someone removes the skip, it must go green if and only if the bug
is gone. Nobody reads it closely before that day. So the way it can go wrong is
by pinning the bug's mechanism instead of the damage the bug does.

The wrong version asserts steps the buggy code happens to take on the way to
the damage. A fix changes those steps. The test then fails under a correct fix,
and whoever unskips it either weakens the assertion or goes looking for the
wrong fix.

HEU-784 wrote one this way. A writer lost its tree lock and then placed a user
under a parent that another writer had removed in the meantime. The test
required that placement to return no error. But that placement is the bug.
Any correct fix refuses it, and a refused call returns an error. So the test
could never pass.

The fixed version asserts what must hold whatever the fix does:

- No event placing that user under the removed parent is in the stream.
- The next write to the tree succeeds.

It leaves out how the late writer is turned away. A refusal and a catch-up are
both fixes, and the test lets either through.

**Before you skip the test, write down two plausible fixes and check the test
passes under both.** A `go test -overlay` copy of the production file is enough
to try each one without touching the tree. If the test only passes under one,
it is pinning a design, not a bug.

The sibling case goes the other way. If the expected outcome depends on what
the late writer did, decide it from what was durably recorded, such as the
event stream, not from the error the writer returned. An error can come after
an append that landed.

## A double inherits the gaps of what it embeds

See [test-doubles.md](test-doubles.md).

## Mutate the twin that decides the behavior

A shared suite runs one case against every store twin. A mutation only proves
something against a twin whose implementation can tell the correct behavior
from the mutated one.

`MemoryTreeStore` only appends rows. Its slice order is therefore the order the
rows were written, which is also their time order. A case asserting that the
newest tombstone wins passes on the memory twin under "newest wins", and under
"last match wins" too. Those two rules pick the same row in an append-only
slice.

Postgres has no such order. Only its `ORDER BY` decides which row comes back.
So mutate the Postgres side, for example by reversing the sort to ascending, and
watch the case fail there.

The same mutation applied only to the memory twin survives. That survival says
nothing about the test. Record which twin a mutation was applied to, and which
twin failed.

HEU-811 is where this came up.

## A new sort key can hide the one before it

Adding a key to an `ORDER BY`, or a tie-break to a comparator, changes what the
existing cases prove. A case that pinned the first key did so only while
nothing else ordered its rows. If its fixture happens to order the rows the
same way under the new key, the case passes under either key. The first key
has lost its only test, and nothing turns red.

HEU-803 added `id DESC` behind `removed_at DESC`. Both existing "newest
tombstone" cases placed the later removal second, so it also had the higher
id. An adversarial reviewer ordered Postgres by id alone and dropped
`removed_at` entirely. The whole suite passed on both stores.

When you add a key:

- Find every case that pins an earlier key.
- Give at least one of them rows where the new key and the earlier key
  disagree.
- Mutate the earlier key away and watch that case fail on the twin that
  decides it.

## A sort can pass its test without the ORDER BY

MLM-1373, 2026-12-28.

A query can return rows in the right order with no `ORDER BY`. An index scan or
a join can happen to give that order. A test of the sort then passes with the
sort taken out.

`TestPostgresRefunds_ReadsTheItemsByLine` met this. It updates line 1, which
moves that row behind line 2 in the table. It reads through a pool with index
scans, bitmap scans, hash joins and merge joins turned off. The rows then come
back in table order unless the query sorts them.

Take the `ORDER BY` out and watch the test fail.

## Deleting a tie-break from a stable sort proves nothing

Rust's `sort_by` and `sort_by_key` are stable. A comparator that ends
`.then(a.cmp(&b))` on indices that start in ascending order gives the same
order without that clause. Deleting it is an equivalent mutation. Every
test passes. To check that a test pins the tie-break, reverse it to
`.then(b.cmp(&a))` and watch that test fail. Came up in HEU-997.

## Prove a chain check on its own with `%.0w`

A test that checks both an error's text and its chain usually fails on the text first. Revert a fix and the text leaks, so the chain check never gets to fail on its own. The suite goes red, and nothing has shown the chain check can catch anything.

Wrap the replacement and the original together, and hide the original's text:

```go
fmt.Errorf("open database pool: %w%.0w", replacement, original)
```

`%.0w` prints nothing but still wraps. The text now matches the fixed text, and `errors.As` still finds the original. Only the chain check can fail.

HEU-867 used this to show `RequireNoDriverParseError` failing on all 10 pgx cases with no password window reported.

## Changing what an error wraps changes what its classifiers see

`errors.As` returns the first match in the chain. Wrap a different error with `%w` and every classifier downstream reads a different code. Nothing fails. A test written for one code keeps passing, but it now runs a different branch.

Mutate the classifier, not only the wrapper. Add the code to the set it checks, and the test named for that code must go red. If it stays green, it no longer guards its case.

HEU-815, 2026-11-14. A first draft of a new divergence error wrapped the position lookup's `USER_NOT_FOUND` where the old retry error had wrapped the add's `USER_ALREADY_EXISTS`. The reject-evidence subtest for `USER_ALREADY_EXISTS` stayed green. With that code added to the refusal set, the subtest failed at the base and passed on the branch. Wrapping the add's error again made it fail under the mutation once more.

## Count what a table test selects, not what completes

A table test that filters its cases can pass on zero of them. Rename a case, or change the field the filter reads, and nothing runs. The test is still green. Assert the count after the loop.

Count before `t.Run`, not inside the closure:

```go
selected := 0
for _, tc := range cases {
	if tc.Name != "slash" {
		continue
	}
	selected++
	t.Run(tc.Name, func(t *testing.T) { ... })
}
require.Equal(t, 1, selected, "cases selected")
```

A counter inside the closure fails the parent under `-run`. `t.Run` returns without running a subtest the filter skips, so a count of completed subtests comes up short whenever someone runs one case by name. It also adds a second failure on top of a real one, because `require` stops the subtest before the increment.

HEU-867 hit both. The first version counted inside the closure, and the targeted re-review caught it.

## A cleanup glob can delete tracked files

Delete generated files by exact name, never by pattern. A file a failing run
writes can share its name pattern with files the repo already tracks. A glob
meant to remove the new one removes the tracked ones too, and nothing warns.

Run `git status` after any cleanup that matches a pattern. A tracked file the
cleanup removed shows up as deleted, and `git checkout -- <path>` restores it.

## Mutating the worker under a Go integration test

Mutate a copy of the engine, never the tracked `.rs` files. Editing the tracked
source leaves `engine/target/` built from a mutant, and the next honest run uses
it.

1. Copy `engine/` without `target/` into a scratch directory, along with any
   file the crate reaches outside `engine/`, at the same path relative to it.
   To find those files, grep the crate's sources for `include_str!` and
   `include_bytes!`, and read each path against the depth of the file it sits
   in. A path can sit on the line after the macro, so print some context:

   ```bash
   grep -rn -A2 --include='*.rs' -E 'include_(str|bytes)!' engine | grep -v '^engine/target/'
   ```

   On 2026-11-30 this turned up `internal/currency/minor_units.csv`. A copy that
   misses such a file fails to build, and rustc names the path it could not
   read.
2. Build the untouched copy with its own `CARGO_TARGET_DIR`.
3. Copy `internal/networkengine/transport_test.go` into the scratch directory.
   Point both `workerBinaryPath` and `engineSourceRoot` at the scratch copy.
4. Run `go test -count=1 -overlay` with an overlay that replaces
   `transport_test.go` with that copy. Record how many tests passed. Stop if
   any failed. A copy that fails before the mutation proves nothing about the
   mutation.
5. Apply the mutation to the copy.
6. Rebuild the copy with the same `CARGO_TARGET_DIR`. Stop if the rebuild
   fails. A mutant that does not build is not a caught mutation.
7. Run the same `go test -count=1 -overlay` again. Compare its counts with
   step 4's. The mutation is caught when a test that passed in step 4 now
   fails.

`-count=1` is required on both runs. Go's test cache does not recheck files
outside the module, so it does not see the scratch worker being rebuilt.
Without the flag, step 7 can replay step 4's cached pass.

Overlaying only the binary path works until a tracked `.rs` file changes. The
suite refuses a worker binary older than the sources under `engineSourceRoot`.
With that root still on the tracked tree, the scratch binary is compared against
sources it was not built from. A fix committed after the scratch build makes the
binary read as stale, and the run stops before any test asserts. Pointing the
root at the copy compares the binary with the sources it was built from.

## A mapped covering case must run the code the deleted case ran

A table that maps each deleted test to a covering case reads as complete,
whatever it actually covers. A row is only true if the covering case runs the
production function the deleted case ran.

Before marking a deleted case covered, name the function it exercised. Mutate
that function and watch the covering case go red.

HEU-864 mapped "DeleteNode does not cross tree boundaries" to a case written
through `ProjectRemoval`. That path never called the memory store's
`deleteNode`. `UndoRootProjection` did. Dropping the tree check from
`deleteNode` passed the whole suite until a case drove the undo. MLM-1251 later
renamed `ProjectRemoval` to `ProjectChange` and removed `UndoRootProjection`.

A rule written across several branches can be pinned for only one of them.
Delete that branch and its test, and the rule goes unpinned for the branches
that remain. When a deleted test pinned an order against a surviving branch,
give every other branch the rule covers its own case. Then swap the branches and
watch the case go red.

HEU-912 deleted the incomplete-load branch of `treeLoadFailureMessage`. It also
deleted the test that joined an incomplete load with a rejection. The rule was
that an error from a load that reached the engine outranks a rejection. The
replay branch follows the same rule. No test had checked the message for a
replay error joined with a rejection. A review caught it. The new test went red
when the replay and rejected branches were swapped.

## A one-direction test of a scoped write passes a scope-blind pick

A write that must stay inside one tree can lose its tree filter and still pick
the right row, because of insertion order or id order. A test that only removes
the row inserted second passes any scope-blind write that takes the newest or the
highest id.

Test a scoped write in both directions. Assert what it must leave alone, such as
the other tree's rows and projected version. Seed the untouched side with state
the write could plausibly reach.

HEU-864's first cross-tree undo case undid only the second root. Three scope-blind
mutations, one on memory and two on Postgres, passed it.

## A complexity guard only bites under one input order

A visit-count test can pass a quadratic walk if its input lets every walk after
the first end at once.

HEU-917's test counts sponsor-walk visits on a 1,000-node chain. The walk skips a
start whose node is already finished. With the root at slot 0, each later start
takes one step and meets a finished node. The count is 1,000. With
`Visit::Done => break` mutated to `Visit::Done => {}`, it is 500,500, and the
test fails.

Put the leaf at slot 0 instead and the first walk covers the whole chain. Every
later start is skipped, so the mutated walk also counts 1,000 and the test
passes.

Order the input so the long walks come last. Then prove it with the mutation the
guard exists for.

Give the count a lower bound too. A counter that is never incremented reads 0,
which passes an assert that only has an upper bound. HEU-917's first red run
failed on that lower bound with "made 0 visits".

## Adding a clause can unpin an earlier one

HEU-914, 2026-11-09.

A boolean grows one clause at a time. Each clause gets a test. A mutation that
removes the clause proves the test can fail. A clause added later can make an
earlier clause's test pass without the earlier clause. The earlier mutation then
survives. Nothing reports it.

`attemptHonored` in HEU-914 is the example. Removing `prep.snapshotReadFailed`
first failed the failing-Get test. A later change added
`a.Version <= prep.loaded`. That clause honored the same test's attempt by
itself. The test then passed with `snapshotReadFailed` removed. An adversarial
review found it. A new test puts the attempt above every projected version.
Only the read-failure clause can honor it there.

After you add a clause to a boolean, run the mutation for each earlier clause
again. If one survives, give that clause a test the new clause cannot reach.

## Run a new test against the old code

HEU-890, 2026-11-10.

A test written for a change can pass on the code before the change. Three of
the first four new tests for HEU-890's `nextTarget` did. Copy the base commit
outside the worktree, put the new test file in it, and run it. Then put back
only the parts of the change the test is not about, and run it again. The test
that pins the change is the one that fails only there.

`go test -overlay` runs the new tests against the old code without a copy or a
checkout. HEAD and the working tree do not move, so it also works after the
change is committed, to recover failing-first evidence. MLM-1152, 2026-11-30.

`<change>` below is the last commit of the change, and `<base>` is the commit
before its first.

1. List the production files the change touched with
   `git diff --name-only --no-renames <base> <change>`, leaving out the tests.
   Without `--no-renames`, a renamed file shows only its new path. Swap the
   ones that hold the behavior the test is about. Leave a file unswapped when
   anything still in the build needs a definition its base version lacks. That
   can be the new test or a production file you do not swap. Swap it and the
   build fails, naming the missing symbol. If that file also holds the
   behavior, the overlay cannot take one out without the other. Use the copy
   method above.
2. Check that no commit after the change touched the files you swap.
   `git log <change>..HEAD -- <files>` should print nothing. Otherwise the
   overlay drops later work along with the change.
3. Start from a clean `git status` for the whole worktree. The overlay reads
   the working tree, not HEAD, and so does every package the test imports. An
   uncommitted edit vanishes from a file you swap and stays in every file you
   do not.
4. Write each file's base version to a scratch directory, for example
   `git show <base>:internal/networkengine/tree_writer.go`. A file the change
   added has no base version. Map it to `""` instead, which leaves it out of
   the build. For a renamed file, map the new path to `""` and the old path to
   its base copy. The overlay adds a file that is not on disk.
5. Write an overlay file that maps each tracked path to its scratch copy. Use
   absolute paths.

   ```json
   {"Replace": {
     "/abs/worktree/internal/networkengine/tree_writer.go": "/abs/scratch/tree_writer.go",
     "/abs/worktree/internal/networkengine/added_by_the_change.go": ""
   }}
   ```

6. Run the new test with the overlay, and again without it.

   ```bash
   go test -overlay /abs/scratch/overlay.json -run '^TestName$' -count=1 ./internal/networkengine/
   ```

The test files are not in the overlay, so they run as committed. A test that
pins the change fails with the overlay and passes without it.

With a clean working tree, the overlay run is HEAD with the swapped part of the
change taken out, not the base commit. Every production file you did not swap
stays at HEAD, including
any that moved after `<base>`. That is the question a new test has to answer:
does it fail because that part of the change is missing? To run against the
base commit as a whole, copy it instead, as above.

## An ordering fixture whose orders agree tests none of them

2026-11-11.

A test that checks results come back in append order passes on a store that
sorts by name or by ID, if the fixture appends in name order with IDs
ascending. The three orders are one sequence, so the test cannot tell them
apart.

A fixture for "returns in append order" appends in an order that differs from
every other sortable key. Write one record twice, with another in between.
Put a record the query should exclude first, so a limit applied before the
filter fails too. Each ordered query path gets its own such fixture. A path
that only runs with a limit is a separate path.

## Relaxing an absolute assertion keeps the relation it encoded

2026-11-11.

An assertion on exact values often says more than the values. Two exact
positions with a gap between them, around a record from another group, also
say that record took the position in the gap. That means positions count
across groups. Replace the values
with "positive and increasing" and that property goes unchecked. A store that
numbers each group separately then passes.

When an absolute value is ruled out, write down every relation the old values
implied. Keep each one as a relative check. A between-ness check, where the
other record's position is above the first and below the second, holds even
when the sequence has gaps.

A count after concurrent writes has the same blind spot. One record repeated
in place of a missing one keeps the count. Compare the sets of IDs instead.

## A mutation written before a retry loop can deadlock

2026-11-12.

A mutation that sends on a channel or takes a lock can block the second time
the test calls the code. A test that gains a retry loop after the mutation was
written calls it again. The run then ends at go test's timeout, not at the
assertion the mutation targets. That reads as a catch, and it is not the catch
you meant to prove.

Write a mutation's side effect in a form that cannot block, such as a select
with a default. When a test changes shape, re-run every mutation row that
targets it, and check the failure message again.

HEU-939 hit this. A mutation that leaked a lock slot blocked on the second of
twenty ended-context attempts.

## A timeout assertion needs a floor, and a hold longer than the cap

2026-11-12.

A test that expects a call to time out passes on code that fails at once. Both
return the deadline error. Require the call to have waited at least its
context's duration, measured from just before the context was made.

A test that expects a call to keep waiting passes on code that gives up on its
own fixed timer, if the test releases before that timer fires. Hold the
resource for longer than the longest cap you need to rule out.

Any finite hold leaves a cap just past it. The hold is a choice, not a proof.
Say which caps it rules out.

HEU-939 hit both. A lock that failed at once passed the timeout case, and a
lock that gave up after one second passed while the test held the tree for
300ms.

## A mutation copy inside the checkout is source to a module-wide guard

2026-11-14.

A guard that walks from the module root reads every Go file under it, ignored
by git or not. A reviewer's mutation copy of the module under the checkout
becomes the guard's input. The next mutated copy there turns `go test ./...` red
on that machine, and CI never sees it.

Stop the walk where the go tool stops. Skip any directory below the root that
holds its own `go.mod`, any name that starts with a dot or an underscore, and
`testdata`.

HEU-884 hit this. The main checkout's `docs/plans` held reviewer copies of the
module, each with its own `go.mod`.

## Restoring a structure's own snapshot cannot show the restore was refused

A test that restores a snapshot onto a structure, then reads the structure
back, passes on a refused restore. It also passes on an accepted one, when the
snapshot is the structure's own. Both leave the same content.

Restore a valid snapshot that differs from what the structure holds. An
accepted restore then changes what the read-back sees. Check the two differ
before the restore, so the test does not rest on that assumption.

HEU-1024 hit this. With the fake's held-structure check on restore disabled,
the read-back assertion still passed. Only the error comparison failed. The
read-back started failing too once the test restored a smaller snapshot.

## An order mutation moves a check past everything in between

2026-11-19.

To pin that check A runs before check B, a mutation moves A to just after B. A
then also runs after every check between them. Each of those order boundaries
breaks too. Rows other than the one under test can fail.

Name that set before the run. Read "fails while the rest pass" as every row
outside the predicted set passing. A row outside the set that fails means the
mutation did not land where you think. So does a row inside the set that passes.

HEU-1082 hit this. Moving a depth check past a later check also moved it past a
root-sponsor check. That order's row failed with the new one.

## A round trip through one serializer cannot see a field the snapshot drops

A round-trip test serializes a structure, restores it, and compares the
re-export with the original. Both sides go through the same serializer. A field
the snapshot never writes is missing from both. The comparison passes. The
restored structure still lacks that state. Its next mutation can go a
different way.

Restore a copy partway through a sequence of operations. Run the remaining
operations on the copy and on the original. Compare the two after each one.

Prove each half with its own mutation. Skip a field on deserialize only, and the
re-export comparison fails. Skip it in both directions, and only the replay
fails.

## A pinned count needs a fixture row on each side

2026-11-24.

A guard that requires an exact count can pass a mutation that keeps only one
bound. A fixture row one above the count fails under `!=` and under `>` alike.
With only that row, the guard can be loosened to `>` and every test stays
green. The loosened guard then misses the count falling. A call that gets
dropped looks the same as no change.

Give an exact-count rule one fixture row below the count and one above it. Set
up each row so the other rules hold. Then the row fails on the count alone.

A pinned count of zero has no row below it. A count cannot be negative. With a
pinned count of zero, `!=` and `>` give the same result. The row above the
count is enough.

## Put the mutant definitions where the reader is

An overlay mutant lives in ignored scratch. Its JSON names absolute paths in one
worktree. A PR body that cites those files gives a reviewer nothing to rerun.
Write each anchor and replacement into the PR body itself. Do the same for any
helper a mutant appends. Found in review for HEU-1114 on 2026-11-25.

## A new error variant beside the old one is not a compile-time guard

2026-11-29, HEU-1132.

Splitting an error into a new variant looks like it makes a revert fail to
build. It does not while the old variant survives for other callers. A site
moved back to the old variant still compiles. An exhaustive match still
covers it.

Two mutants showed what catches the revert. The first put one matrix site back
on the old variant. The second did the same to two binary sites. Both compiled.
Each failed the unit tests that match the new variant by name. Each also failed
a contract fixture on the message text.

Give every site that builds the new variant a test that matches it by name.
Pin the message text in a fixture as well.

## A round-trip check needs a restore-side mutant

2026-11-29, HEU-1127.

A round-trip equality check compares a restored copy's export with the
original's. A mutant that changes serialize and deserialize together leaves
both exports the same. The check passes. The mutant proves nothing about
it.

`#[serde(skip)]` is that kind of mutant. It drops the field from the export
and from the restore. `#[serde(skip_deserializing)]` drops it from the restore
only. The export stays honest. The restored copy differs. The check
fails.

Mutate only the restore side to show a round-trip check can fail.
Give the mutated field a non-default value in the test data, because a
skipped field restores to its default.

## A two-fault row pins one pair of checks

2026-11-29, HEU-1131.

A table that compares error codes shows which code each input gets. It does
not show the order of the checks. A row that trips two checks at once pins
the order of those two checks only.

To pin a whole order, give each check a row that trips it together with the
check just after it.

Such a row pins its pair only when every earlier check passes. An earlier
check that fails answers first and hides the pair. The two checks must also
give different errors. If they give the same error, swapping them changes
nothing the row can see.

In the Go fake's `CreateMatrixTree`, the tree-exists check comes first and
the width-range check comes next. A row that sends width 1 to an existing
tree trips the tree-exists check and the width-below-2 check. It pins those
two.
Width 1 passes the width-range check. So that row cannot catch the
tree-exists check moving below the width-range check. A row that sends
width 300 to an existing tree trips the tree-exists check and the
width-range check. That row puts the tree-exists check first.

## A window the public call cannot reach can be tested one step down

2026-12-01, MLM-1164.

Some guards cover a window that no call through the public API can force
on demand. A mutation that removes such a guard survives every test that
goes through that API. When the guarded step is a method or function the
test package can call, call it directly. Put it in the state the window
leaves behind, and assert what the guard is there to keep.

This works only when the step can be called on its own. A step inlined into
a larger function, or one the test package cannot reach, has no such seam.

In `PostgresEventStore`, `versionConflict` reads the stream's version after
an insert loses the version race. It reads on a context detached from the
caller's. The window it guards is a caller's context that ends between the
lost insert and that read. No call to `Append` lands there on demand.
`TestPostgresVersionConflict_ReadsTheStreamsVersionAfterTheCallersContextEnds`
calls `versionConflict` with a context that is already canceled, on a
stream with committed rows. It expects a `*ConcurrencyError` with the real
version. Without the detached context, the read fails on the canceled
context and the test fails.

## A no-regression bar needs a differential against main

Rows and mutants test the shapes someone thought of. To show a fake change
regresses nothing, generate the fault combinations. Run each one through the
worker, main's fake and the branch's fake. Count the inputs where main agreed
with the worker and the branch does not. Main's fake runs through an overlay of
main's copy of each test file that differs.

MLM-1220's rows passed while a generated run found 114 such inputs. A
three-fault run later found 108 more.

Prove the harness can fail. Run it against a fake known to regress, and expect
a nonzero count. Check that both runs fed the fake the same bytes. Record a
checksum of each input, and diff the decoded input where the checksums differ.

## Mutate a comparison's boundary, not only its outcome

A mutation that removes a check proves the check matters. Only a boundary
mutation proves the boundary is tested. A boundary mutation changes `<` to
`<=` or `>` to `>=`.

MLM-1293's sponsor depth check accepts a sponsor when `sponsor.depth <
node.depth`. With the check disabled, its tests failed. That made it read as
pinned. With `<` changed to `<=`, every test still passed. No test held a
sponsor at the same depth as its member. Commit `2803d202` added
`validate_restored_rejects_a_sponsor_at_the_same_depth` to cover that case.

## An overlay does not reach a test that reads source files

`go test -overlay` changes what the compiler reads. It does not change what a
test reads from disk. A test that walks the tree with `os.ReadFile` still sees
the real files. An overlay mutant passes such a test without being checked.

Edit a real file in a scratch copy to check that kind of test. MLM-1313 found
this with `TestOnlyTheEventStoreInsertsIntoEvents`.
