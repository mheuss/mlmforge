# A total both branches raise merges with no conflict and comes out wrong

A test can pin a literal total of a list, such as the number of commands times
the number of cases. Two branches that each add one item raise that literal to
the same new number. Git sees the same line on both sides and keeps it. The
merged tree holds both new items, so the right total is higher than either side
wrote.

A conflict elsewhere in the file does not protect you. Git merges the total's
line on its own, outside the conflict hunk, and nothing marks it.

## Derive the total from the list

Compute the total from the list the test already holds. For example, write
`len(commands) * len(cases)` in place of a literal. Then the total follows the
list through any merge, and two branches cannot both set it to the same wrong
number.

## Run the suite on the merged tree

Some totals have to stay literal. For those, run the suite on the merged tree
before you commit the merge. Do this even when Git reported no conflict in the
file that pins the total.

## Example

MLM-1007 merged `origin/main` after PR #313 landed. Both branches had added one
write command, and each had raised the same pinned totals by one command's
worth. The file had a conflict hunk in a different place. Git merged the
totals' line silently, and the merged value counted one new command, not two.
The merge commit raised the totals to cover both.
