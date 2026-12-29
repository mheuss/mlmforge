# Cobra commands and their argument rules

Setting `Args` on a cobra command does not make it refuse anything. Whether the
rule runs depends on the command being runnable, and on no help flag being
present.

Read in cobra v1.10.2, measured against the built binary on 2026-09-21 and
2026-09-22 for HEU-834.

## A command with no run function ignores its `Args`

Cobra returns the help error for a command with neither `Run` nor `RunE` before
it validates arguments. The help is printed and the process exits 0.

So a group that only holds subcommands accepts anything:

```
mlmforge tree bogus      rc 0   help text, no error    (before HEU-834)
mlmforge tree bogus      rc 1   unknown command "bogus" (after)
```

Giving the group a `RunE` that prints help is what brings `Args` into reach.
`cobra.NoArgs` then does the refusing.

```go
Args: cobra.NoArgs,
RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
```

The root command behaves differently. It fails earlier, while cobra resolves
which command was meant, and that check applies only to a command with no
parent.

## A leaf with no `Args` takes whatever it is given

A runnable command with no `Args` rule accepts stray positional arguments and
runs. For `migrate up` that meant a mistyped argument applied the migration and
exited 0. Set `cobra.NoArgs` on every leaf that takes no positional arguments.

## `--help` bypasses the rule

Cobra handles the help flag before it validates arguments. So
`mlmforge migrate bogus --help` prints help and exits 0, even with `NoArgs`
set. Nothing runs. `-h` does the same. `mlmforge help migrate bogus` also
prints the migrate help and exits 0.

That exit 0 is the intended behaviour. The operation asked for is help. It
ran. See
[An exit code says whether the operation asked for was performed](#an-exit-code-says-whether-the-operation-asked-for-was-performed).

## A required flag accepts a blank value

`MarkFlagRequired` makes cobra check that the flag was given, not what it
holds. `--reason ""` counts as given. So `--reason "$REASON"` passes that check
when the shell variable is unset.

The command has to refuse the blank value itself. `cmd.Flags().Changed` tells a
flag given with a blank value from a flag that was left out. `checkReasonFlag`,
`checkIDFlags` and `timeFlag` in `cmd/mlmforge` use it.

## A flag's `Set` must not refuse a repeat

Cobra parses the flags twice for a shell completion. A `Set` that returns an
error the second time ends the completion with no suggestions. Count the uses in
`Set`, and refuse the repeat in `RunE`. `orders load --file` does this.

## How the binary holds new commands to this

The `cmd/mlmforge` tests walk the command tree. One walk sends an unknown
subcommand to every group. The other sends a stray argument to every command
with no subcommands. A command added without the rule fails one of them, with
no case to write by hand.

A leaf that genuinely takes a positional argument will fail the leaf walk. That
is the point to decide how the walk should treat it, not to delete the walk.

## Errors do not print a database URL typed in the wrong place

A database URL goes in `--db-url`. It can hold a password. An error often prints what was typed.

- A command that runs refuses an argument that holds `://`, `@` or `=`. It exits 1 and does not print the argument.
- It also refuses a flag's value that holds one of those, before it does any work. The error names the flag and leaves out the value. The check skips `--db-url`. Flags with a mark have their own rule below.
- An unknown command at the root and a mistyped flag get the first refusal when the error text holds one of those. The error does not name the flag, because the name can be the URL itself. A mistyped `--` flag whose name holds `:` is not named either.
- A group such as `mlmforge links` refuses such an argument too. It only prints its help, so it does not check its flags' values.
- `--help` and `mlmforge completion` ignore the argument.
- `__complete` and `__completeNoDesc` are cobra's hidden commands for shell completion. `mlmforge` replaces a word that can hold a URL before cobra sees it. A flag that `mlmforge` defines keeps its name.

`newRootCmd` sets up the checks on arguments and flags. `execute` does the rest. A test walks every flag of every command. It covers a new command and a new flag.

The check refuses such a value for a new flag, unless its author marks the flag with `markFlag`. There are two marks.

- `fileFlag` is for a path. A real path can hold `=` or `@`. The command refuses the value only when it cannot reach the path. So the error also leaves out a mistyped path that holds one of those.
- `textFlag` is for free text. The command refuses the value only when Postgres cannot store it as text. No error may print a value that holds one of those.

`--reason` is free text. `mlmforge` saves it without the whitespace around it. Commands that show it leave nothing out. They show a URL typed there with its password.

## An exit code says whether the operation asked for was performed

Exit 0 and exit 3 both mean it was performed. Exit 0 does not say whether
everything downstream of the operation succeeded. Exit 3 says one downstream
step was not observed to finish. Exit 4 means a refusal was not confirmed as
stored. Only a refusal whose code is one that is stored can exit 4.

1. `mlmforge tree bogus` exits 1. The operation asked for does not exist (HEU-834).
2. A run can succeed and still fail to release the worker and pool. That run exits 0. The release failure goes to stderr. A write command whose tree lock release failed does the same.
3. A write command (`tree add-root`, `tree place`, `tree place-from-tank`, `tree drop-from-tank`, `tree remove`, `tree move`) can confirm its append and still fail to project. The command then reads the tree's projected version. It exits 0 when it observed the appended version or later. It exits 3 when it did not (HEU-777). The exception is `tree remove` when the removal's tombstone matched fewer active rows than the users the event removes. That case exits 3 even at or past the appended version (HEU-1049). The projection failure goes to stderr in every case.
4. `tree reject-event` appends a rejection of the stream's last event and tries to project it (HEU-850). Its exit code follows what the command observed.
   - It exits 0 when the rejection was projected without error.
   - It exits 0 when the rejection was already projected.
   - It exits 0 when projection returned an error and the store was then observed at or past the rejection's version.
   - It exits 3 when it appended or found a pending rejection, projection returned an error, and the store was not then observed at or past the rejection's version. This holds whichever run appended the rejection.
   - It exits 1 on any other failure. That includes a refusal that appended nothing, and an append whose outcome it could not confirm.

   A rerun that finds a rejection already in the stream still requires `--admin-id` and `--reason`. It records neither.
5. `tree show-person` exits 0 when it showed the person, even when the stored tree is behind its saved events. The operation asked for is the lookup. It ran. Its output says how the two versions differ. It exits 1 when the tree does not exist, when the person is not in the tree, and on any other failure (MLM-1316).
6. `tree place`, `tree place-from-tank` and `tree remove` store some refusals as events (MLM-1312). The change asked for was not made. So a stored refusal exits 1. Stdout names the event and its stream. When the command cannot confirm that the refusal was stored, it exits 4. Stderr then gives the refusal and why it was not confirmed.
7. `events deliver` hands saved events to each subscriber (MLM-1313).
   - It exits 0 when each subscriber was skipped, or was run to its end with no parked event in `failed`.
   - It skips a subscriber whose lock another run holds. That does not change the exit code.
   - It exits 1 when a subscriber it ran has a parked event in `failed`, when that run stopped early, or on any other error.
   - It exits 1 when a subscriber did not release a database connection. No later subscriber runs.
   - The first SIGINT or SIGTERM prints a stopping notice on stderr and asks the run to stop. A run that stops this way exits 1. A signal sent after the notice ends the process. A shell then reports 130 or 143. A second signal sent before the notice can be lost. A script's background job can start with SIGINT ignored. A second SIGINT then does nothing. Send SIGTERM, wait for the notice, and send SIGTERM again.
8. `cases list` and `cases show` exit 0 when they printed what was asked for (MLM-1314). An empty list exits 0. `cases show` exits 1 when the case does not exist.
9. `cases withdraw` exits 0 when it closed the case (MLM-1314). It exits 0 even when it then fails to print the result. A closed output pipe is different. SIGPIPE can end the command after the case has closed. A shell then reports 141. Check with `cases show`. It exits 1 when the case is a `tank` case or is already closed. It also exits 1 on any other failure.
10. `links create`, `links replace`, `links list` and `links history` show and change which saved structure a plan structure pays on (MLM-1328).
    - `links create` exits 0 when it made the link. It also exits 0 when the plan structure already had that link. It then saves nothing. Its output says so. It also says that the admin ID and reason were not recorded.
    - `links replace` exits 0 when it replaced the link. It exits 1 when the active link names another saved structure than `--current-saved-id`. Stderr then names the active one, unless the new saved ID was refused first.
    - `links create` and `links replace` exit 0 even when they then fail to print the result. A closed output pipe can end them after the link was saved, as it can `cases withdraw`. Check with `links history`.
    - `links list` exits 0 even when some structures have no usable link. The operation asked for is the list. Its output counts them.
    - `links history` exits 0 even when the plan structure never had a link. It reads no plan. So it cannot tell whether a plan has the ID.
    - A closed output pipe can end `links list` and `links history` too. A shell then reports 141.
    - Each one exits 1 on any other failure.
11. `timezone set` and `timezone show` change and show the company's time zone (MLM-1375).
    - `timezone set` exits 0 when it recorded the change. It also exits 0 when the last recorded change already had that zone and date. It then saves nothing. Its output says so. It also says that the admin ID and reason were not recorded.
    - `timezone set` exits 0 even when it then fails to print the result. A closed output pipe can end it after the change was saved, as it can `cases withdraw`. Check with `timezone show`.
    - `timezone show` exits 0 when no zone is set. Its output says so. A closed output pipe can end it too. A shell then reports 141.
    - Each one exits 1 on any other failure.
12. `orders load` saves the orders of a file (MLM-1372).
    - It exits 0 when it read the whole file and refused no order. A dry run and an empty file count too. An order that was already saved is not a refusal.
    - It exits 1 when it refused an order. A refused order does not stop a load.
    - It exits 1 when it stopped early, at a database failure, a signal or a file it can't read. A load has then saved the orders before that point. After a failed save, the order in hand may or may not be saved. Load the same file again.
    - A pipe is the exception. A stopped load that reads a pipe can exit 0 before the whole file was read. Use a regular file.
    - It exits 1 when it could not start, such as when the file is missing or the database can't be reached.
    - During the load, the first SIGINT or SIGTERM prints a stopping notice on stderr and finishes the order in hand. The counts are then printed. A signal sent after the notice ends the process with no counts.
    - Its exit code depends only on the load, even when it then fails to print. A closed output pipe can end it after some orders are saved. A shell then reports 141.
13. `streamline create`, `join`, `remove`, `set-allowance`, `show`, `load`, `reject-event` and `rebuild-tables` work on a saved streamline (MLM-1326).
    - `create`, `join`, `remove` and `set-allowance` exit 0 when the change is saved and the store holds it. They also exit 0 when an earlier run with the same `--request-id` saved the change and the store holds it. `set-allowance` also exits 0 when it had nothing to change. Stdout says which of the three it was.
    - Those four exit 3 when the change is saved and the store was not observed to hold it. Run `streamline load`, or the same command with the same `--request-id`. When the warning names `streamline rebuild-tables`, run that instead.
    - Before you run a `set-allowance` again, check the streams with `streamline show`. A run that saved no change did not use up its request ID. Running it again can undo a change that was made since. `show --user-id` does not say which streams are frozen.
    - Those four exit 1 when they cannot tell whether the saved event was rejected.
    - `join` can store a refusal as an event. It then exits 1, or 4 when it cannot confirm that the refusal was stored. This is the rule for `tree place` too. Suppose `join` is refused because the sponsor is not in the streamline, and a refusal is already saved under its `--request-id`. It exits 4 when that refusal is on another streamline, names another person or sponsor, or cannot be read.
    - `join`, `remove` and `set-allowance` also exit 1 when the event that an earlier run saved was rejected. The change then needs a new request ID.
    - `reject-event` follows `tree reject-event`. Once a later change is saved, a second run for the same event is refused and exits 1. The refusal does not say whether the rejection was saved.
    - `load` exits 0 when the streamline loaded. That includes a load that also applied the last saved event, because the stored rows were one event behind.
    - `show` exits 0 when it showed the streamline, even when the stored rows are behind the saved events. Its output says how the two versions differ. It exits 1 when the streamline does not exist. It exits 1 when `--user-id` names a person who is not in it. It exits 1 when `--stream-id` names a stream it does not have open. It exits 1 when both flags are given.
    - A closed output pipe can end a command after it saved the change. A shell then reports 141. That code does not say whether the change was saved. Run the command again with the same `--request-id`. For `set-allowance`, check with `streamline show` first. For `reject-event`, use the same `--event-id`.
    - `rebuild-tables` exits 0 when it replaced the stored rows. It also exits 0 when nothing differed and it changed no row. Stdout says which. It exits 1 on any failure. When the rebuild itself fails, the error says that no row was changed. An error from before that does not say so. A bad flag is one example. When the commit returned an error, it says that the outcome is unknown and that the command can be run again.
    - A closed output pipe can end `show` and `load` too. It can end `rebuild-tables` before or after the rows are replaced. Run that command again. The list of old rows can be lost then. Do not pipe it into a command that stops early, such as `head`.
    - Each one exits 1 on any other failure.

The same rule gives 1 when a write command cannot confirm the append of the change it was asked for. The operation is not known to have been performed. That applies the rule. It is not an exception to it.

A tree command that rebuilds the tree can print `replaying tree <id>: reached version N, target version M` on stderr (MLM-1234). A streamline command prints the same line with `streamline` for `tree`. `streamline rebuild-tables` goes through the events twice. The first pass prints that line. The second prints `storing the rows of streamline <id>: reached version N, target version M`. A line means that replaying the events has taken ten seconds or more so far. It is not a failure. It does not change the exit code. A closed stderr pipe is different. SIGPIPE can end the command when it prints the line. A shell then reports 141. The replay comes before that run appends anything. So that run saved nothing. An earlier run with the same `--request-id` may have saved the change.

## A command that prints a request ID prints it before it opens the database

Each `streamline` command that appends prints `request ID: <uuid>` on stderr. It does so before it opens the database. An operator who loses the connection then still has the ID that a second run needs in `--request-id` (MLM-1326). `reject-event` takes no `--request-id`. A second run of it needs the same `--event-id`.

`announceRequest` wraps the function that opens the dependencies. Use it for a new `streamline` command that takes `--request-id`.

## Tree and streamline commands share their code

The `structure*.go` files in `cmd/mlmforge` open the database and the worker. They run a command and choose the exit code. They also report a write, a load or a rejection. Both groups use them. A `structureKind` carries the words that differ (MLM-1326).

`TestTreeCommands_PrintWhatIsPinned` compares each tree command's stdout, stderr and exit code with `testdata/tree-output.txt`. A change that alters the output of one of its runs fails it. The runs use stand-ins for the database, the worker and the writer. So the test does not cover the messages of the code that opens them, or the replay progress line. It does not show which errors the real writer returns. The test has no flag that rewrites the file. Change the file by hand when the new output is intended.
