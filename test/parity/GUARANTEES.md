# What the old tool promised, and what Gatehouse does about each promise

The old tool is the terminal cockpit Gatehouse replaces. Its files are named here without folders: `.py` and `cockpit-drc` files are in its `scripts/`, `test_*` files in its `tests/cockpit/`. `file:line` is where the promise is kept in the code.

- **keep**: Gatehouse must do it.
- **drop**: left out on purpose, with the reason.
- **accident**: a side effect of how the old tool was built, not something anyone relies on.

"In DESIGN" says whether DESIGN.md already had it. The ones marked **no** were given to the engine as must-keep.

## The gate

| # | Promise | From | Test | Verdict | In DESIGN |
|---|---|---|---|---|---|
| 1 | Nothing merges unless its checks passed on the exact commit | cockpit_merge.py:395 | test_merge.py:919 | keep | yes |
| 2 | A missing, skipped, cancelled or still-running check is never a pass | cockpit_merge.py:395 | test_merge_checks.py:157 | keep | **no** |
| 3 | A review must exist for the change, or a person writes why not | cockpit_merge.py:557 | test_merge.py:349, 1174 | keep | yes |
| 4 | The review covers the whole change, from where it left the base | cockpit_merge.py:721 | test_merge.py:626 | keep | **no** |
| 5 | A review that crashed, timed out, was too large or said nothing is unfinished, never "nothing found" | cockpit-drc:253, 329 | test_drc_lite.py:656, 663, 1100 | keep | in part |
| 6 | A serious finding left open stays open, even when a newer review does not repeat it | cockpit_merge.py:612 | test_merge.py:748 | keep | **no** |
| 7 | New commits after the review stop the merge | cockpit_merge.py:602 | test_merge.py:906 | keep, stricter | yes |
| 8 | Merging the newest base into the change needs new checks, not a new review | cockpit_merge.py:626 | test_merge_checks.py:271, 374 | keep, another way: Gatehouse tests the merged tree itself and leaves the change alone | **no** |
| 9 | A change that lacks the newest base does not merge | cockpit_merge.py:713 | test_merge.py:1358 | keep | **no** |
| 10 | If the base keeps moving, it stops after 5 rounds and says so | cockpit_merge.py:48 | test_merge_checks.py:710 | keep a limit | **no** |
| 11 | One merge at a time per project; a crash frees the turn | cockpit_merge.py:691 | test_merge.py:1377 | keep | **no** |
| 12 | The merge is tied to the judged commit, so a late push cannot slip in | cockpit_merge.py:1404 | test_merge.py:933 | keep | **no** |
| 13 | "About to merge" is written down first; if it cannot be written, nothing merges | cockpit_merge.py:1401 | test_merge.py:1074 | keep | in part |
| 14 | If the answer is lost, it asks whether the merge happened before calling it failed | cockpit_merge.py:889 | test_merge.py:1064 | keep | **no** |
| 15 | A refusal lists every reason, not only the first | cockpit_merge.py:1393 | test_merge.py:928 | keep | **no** |
| 16 | A blank reason is no reason | cockpit_merge.py:1320 | test_merge.py:1083 | keep | **no** |
| 17 | A reason covers only the open items it names | cockpit_merge.py:620 | test_merge.py:891 | keep: a reason covers only what the person was shown | **no** |
| 18 | A change to the files that define the checks is pointed out | cockpit_merge.py:96 | test_merge.py:962 | keep | **no** |
| 19 | The commit is judged, not a folder with unsaved edits | cockpit-drc:151 | test_drc_lite.py:277, 281 | keep | **no** |
| 20 | Checks run without the person's tokens | cockpit_merge_batch.py:159 | test_merge_batch.py:290 | keep | in part |
| 21 | A check that was killed is not blamed on the change | cockpit_merge_batch.py | test_merge_batch.py:278 | keep | **no** |
| 22 | Tokens never appear in an error message | cockpit_merge.py:160 | test_merge.py:1105, 1142 | keep | **no** |
| 23 | The person's own checkout is not touched when it has edits or is on another branch | cockpit_merge.py:906 | test_merge.py:1042 | keep, slightly looser: git moves it forward only if no edited file is in the way | **no** |
| 24 | The project being judged can never choose the program that reviews it | cockpit-drc:232 | test_drc_lite.py:1039 | keep: checks and settings come from the base | yes |
| 25 | The reviewer can read but not change or run anything, and treats what it reads as data | cockpit-drc:255 | test_drc_lite.py:1058 | keep | in part |
| 26 | A red check can never be waived | cockpit_merge.py:1393 | test_merge.py:919 | **drop**: a person may accept it in writing, and the record shows it | says so |
| 27 | Documentation-only changes may merge with no checks | cockpit_merge.py:840 | test_merge_checks.py:754 | **drop**: 27 tests and a list of exceptions to save a few minutes; local checks are cheap | - |
| 27a | A pull request with no check at all is refused | cockpit_merge.py `merge_run` | test_merge.py | **deliberate difference**: a project with no checks and no sign of tests merges with the note "No checks here, so nothing tested this change."; if there are test files or test settings nobody told us how to run, or the program is missing, it still needs a written reason. Checks come from the base, so a change that adds the first tests counts as "no checks" that once | - |
| 28 | A review counts only if the review tab's session wrote it | cockpit_merge.py:185 | test_merge.py:1118 | **drop** the method: Gatehouse runs the review itself, so nobody hands one in | - |
| 29 | Several part reviews may add up to a whole one | cockpit_merge.py:335 | test_merge.py:643 | **drop**: each version gets one full review | - |
| 30 | Fixes the review desk makes are taken without another full read | docs/drc-desk.md, "Folding findings" | test_drc_lite.py:232 | **drop**: the fixing agent is not the judge of its own fix | - |
| 31 | A merge agent may merge on its own where the owner opted in | cockpit_merge.py:747, 766 | test_merge_desk.py:63 | **drop**: a person approves, always | says so |
| 32 | Several changes can be tested once together and merged back to back | cockpit_merge_batch.py | test_merge_batch.py:126 | **drop** for now: a speed-up. Look again when one team merges over 20 a day | - |
| 33 | It says when code changed and no document did | cockpit_merge.py:104 | test_merge.py:971 | **drop**: one owner's house rule | - |
| 34 | A third review of one change needs a yes | cockpit-drc:300 | - | **drop**: replaced by the limit of 3 tries | - |
| 35 | The branch must be called `lane/NAME`, and the base `main` | cockpit_merge.py:488 | test_merge.py:1184 | **accident** | - |
| 36 | The required check is called `test` unless a private file says otherwise | cockpit_merge.py:440 | test_merge_checks.py:172 | **accident** | - |
| 37 | Refused merges leave no record | cockpit_merge.py:1393 | - | **accident**: Gatehouse records them (`gate.refused`) | yes |

## The life of a task

| # | Promise | From | Test | Verdict | In DESIGN |
|---|---|---|---|---|---|
| 38 | Each writing task gets its own folder and branch; a taken name is refused before anything is made | cockpit:2216 | test_cockpit.py:1676, 2498 | keep | yes |
| 39 | A task that could not start leaves nothing half-made, or says where it is | cockpit | test_cockpit.py:2508, 2527 | keep | **no** |
| 40 | The task text reaches the agent as one piece of text, never as a command | cockpit | test_cockpit.py:2422 | keep | yes |
| 41 | A working agent cannot push, merge or open a pull request by mistake | cockpit_guard.py:383 | test_cockpit.py:2253 | keep; the old guard was honest that it is not a wall | in part |
| 42 | An agent cannot change the settings the gate trusts | cockpit_guard.py:631 | test_guard.py | keep | yes |
| 43 | An agent that waits for a person is shown with how long it has waited | cockpit_hooks.py:679 | test_cockpit.py:3650 | keep | in part |
| 44 | An agent that has gone quiet (10 minutes) is pointed out | cockpit_hooks.py:668 | test_cockpit.py:3614, 3822 | keep: a hung tool must not look like work | **no** |
| 45 | A finished copy is removed only if its work is in the base, nothing unsaved or ignored is left, nothing runs in it, and it is not locked | cockpit_worktree_cleanup.py:139 | test_worktree_cleanup.py:110-190 | keep | **no** |
| 46 | It never forces a removal, and deletes a branch only at the commit it checked | cockpit_worktree_cleanup.py:179 | test_worktree_cleanup.py:201, 216 | keep | **no** |
| 47 | Anything kept is named, with the reason | cockpit_worktree_cleanup.py:206 | test_worktree_cleanup.py:119 | keep | **no** |
| 48 | After a crash each agent carries on in its own conversation, folder and permission mode | docs/cockpit-records.md | test_recover.py:345, 365 | keep, and it must happen without being asked | yes |
| 49 | Recovery deletes and moves nothing, and does not start the same agent twice | docs/cockpit-records.md | test_recover.py:1356, 1833 | keep | yes |
| 50 | A half-written log line is skipped, not fatal | cockpit_log.py | test_recover.py:1858 | keep: the database does this | yes |
| 51 | An agent may not end without reporting to its lead | cockpit_hooks.py:667 | test_cockpit.py:3582 | **drop**: Gatehouse sees the end and the result itself | - |
| 52 | Hand-over notes between one lead session and the next, used exactly once | cockpit_handoff.py:139 | test_handoff.py:415, 1022 | **drop**: no lead session to hand over; state is in the log | - |
| 53 | A to-do list, linked to tasks and struck when they merge | cockpit_todo.py | test_merge.py:1224 | **drop**: `queued` tasks cover "next"; anything more is an issue tracker | - |
| 54 | Read-only research tasks in the main folder | cockpit | test_cockpit.py:1732 | **drop** for now. Used daily by the old owner: the first thing to add back if asked for | - |
| 55 | Tabs, colours, pane sizes, messages between tabs | cockpit_panes.py and others | - | **accident** of living in a terminal | - |

## Read in the code on 26 December

Read, not all of it tested: the engine then had no tests of its own. Row 1 below was run.

| Promise | State |
|---|---|
| 1-9, 12-21, 23-25 | In the code (`gate.go`, `judge.go`, `merge.go`, `hosted.go`, `checks.go`) |
| 10 | In the code, after 10 rounds |
| 11 | One at a time inside the runner. Between programs the branch is moved only if it is still where it was |
| 22 | In the code for git and the host's command line |
| 41 | **Hole.** An agent's own command needs a yes, but a check runs the change's scripts in a copy that shares the project's git data. A test script that ran `git update-ref refs/heads/main HEAD` put an unapproved change on the base, and the task still said "ready" with nothing wrong. The old tool has the same hole. Reported to the engine |
| 44 | **Missing.** Nothing points out an agent that has said nothing for a long time |
| 45-47 | In the code, without the "nothing runs in it" and "files hidden from git" tests; after a crash in the middle it does not look again before removing. Reported |

## What history says

`replay` feeds the past of the old tool's own repository to `engine.Decide`. For each past version of each change, the facts came from git and the host's check records, the old answer from running the old gate's real code on those facts, with the host's answers played back.

| | |
|---|---|
| Changes merged there | 734 |
| Decisions compared | 1,637 |
| Both merge | 651 |
| Both refuse | 986 |
| One merges and the other refuses | **0** |
| Differences on purpose, same answer | 387 also say the approval is old; 322 do not also call an old review "partial" |
| Differences nobody has explained | **0** |
| Not counted: no record of a review or of a reason to skip it | 155 merges |
| Not counted: other gaps in the record | 9 commits missing or squashed, 6 versions nobody is known to have asked about |

How the decisions were made up: 573 changes at the moment they merged; 381 earlier versions of them, just before the next push; 296 and 91 cases of "approved, then the base was merged in" and "approved, then new work was pushed"; the same 296 base updates again, through the old queue.

Read these with care:

- **The record has no approvals by a person.** The replay takes the act of merging as the approval. Without that, Gatehouse would refuse all 734, by design: each needs a person to press Approve.
- **206 of the 573 merges are ones today's old gate would refuse too.** Most were made before it had checks (before 18 October) or its newest-base rule (before 3 November). 14 came later: from the record they look like batches, which test the changes together, and merges made outside the gate.
- **For everything but the 573, the review is assumed good**, so what is compared is checks, newest base, conflicts and moved versions. Where the old gate could have said yes, the case is not counted.
- **What this cannot test.** Taking a rule out of `gate.go` and running it again gives 23 to 537 unexplained differences for: failed check, result from another version, conflict, newest base, old review. It gives none for: open finding, unfinished review, part review, old approval. The record does not hold those facts; `-logs` on the owner's machine covers the first three in part, and the engine's own tests must carry them all.
- **More reviews will run.** Where the text says which commits were reviewed (102 changes), 75 had more work pushed after it. Gatehouse reads each of those again.
- **One of those 206 had a conflict**, which someone settled by hand in another branch. Both gates refuse it as it stood.

## Size

Lines, counted on 26 December while Gatehouse was still being built. Run the count again before quoting it.

| | Old tool | Gatehouse |
|---|---|---|
| Program | 71,420 (56,877 of it in `scripts/`) | 22,471 |
| of that, the part that runs, checks and merges tasks | - | 8,337 (`core`, `engine`, `agent`) |
| Tests | 103,025 | 4,054 so far |
| Guide a newcomer meets | 5,642 lines | `docs/` |

### The daily job

From the old guide, its lead's instructions and 82 days of merges (7 on a middling day, 33 on the busiest):

1. Give an agent a job in its own copy. **Covered**
2. See at a glance who works, who waits and who is done. **Covered**
3. Answer an agent's question or permission request, also from a phone. **Covered**
4. Send a message to a working agent. **Covered**
5. Run the project's checks. **Covered**
6. Have a second agent read the change and get the findings fixed. **Covered**
7. Bring the change up to date with the base and check again. **Covered**, and now by itself
8. Merge it, and clean up the copy. **Covered**
9. Carry on after a restart. **Covered**
10. See what it cost. **In part**: per task, no quota or weekly limits
11. Ask a read-only research question. **Not covered**
12. Keep a list of what is next, with order and holds. **In part**: queued tasks only
13. Discuss a plan with the agent before it starts. **In part**: by message, no separate step
14. Hand over a long session to a fresh one. **Not needed**
15. Run several projects from one place. **Covered**
16. Hunt for bugs, have each find checked by somebody else, and fix only what holds up. **Covered**, by one hunt of a fixed shape; without the old tool's lanes a person steers

"Covered" is what DESIGN.md and the code set out to do; the whole-system tests, not this file, show that it works. Left out on purpose: the rest of the old tool, such as the fleet governor, decision sheets, releases, mail between projects and model-routing rules.
