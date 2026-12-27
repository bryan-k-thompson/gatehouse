# Gatehouse: how it fits together

"Gatehouse" is a working name. One program, `gatehouse`, one file to install, written in Go (no cgo).

**What a person does:** give a coding agent a job, watch it, answer its questions from a laptop or phone, see that the checks passed and a second agent read the change, press Approve, and it is merged. Any brand of agent, any machine.

## Two halves

- **Runner** (`internal/engine`): lives on the machine that has the code. Starts agents, gives each task its own copy of the repository, whose branches are not the project's, runs checks, does the merge. Keeps its own event log on disk.
- **Hub** (`internal/hub`): the web page, sign-in, teams, roles, record, billing. Never runs anyone's code.

`gatehouse up` runs both on 127.0.0.1 for one person. `gatehouse serve` runs a hub for teams. `gatehouse join URL CODE` connects a machine to a hub. The runner always talks to the hub over HTTP, also in `up`, so there is one path to test.

## Folders and who owns them

| Folder | What |
|---|---|
| `internal/core` | shared types (the contract). Ask the coordinator before changing |
| `internal/engine` | event log, tasks, task copies, checks, gate, recovery, hub link |
| `internal/agent` | adapters: claude, codex, gemini, grok, command, demo |
| `internal/hub` | HTTP API, sign-in, organisations, roles, live stream, record, phone notifications |
| `internal/billing` | plans, seats, payments (off until the owner turns them on) |
| `internal/importer` | moving in from other tools |
| `web` | the page, embedded in the binary. Plain JS modules and CSS, no build step, works as a phone app |
| `cmd/gatehouse` | the command line |
| `install`, `docs`, `test` | installers and releases, short docs, whole-system tests |

## Rules that never bend

1. **Nothing lost.** An event is on disk before anything acts on it or shows it. Kill any process at any moment, start again, and every task carries on or says plainly why not. The hub accepts events by (runner, seq), so sending twice is harmless.
2. **Only checked work merges.** The gate opens only when, for the exact commit at the task's head: every check passed, the review is complete with no high finding, and a person approved that commit. A person may override a failed check or finding with a written reason, which is recorded. If the head or the base's checks change, approval is void. Checks are read from the base branch, never from the change.
3. **A person approves, never an agent.** The hub signs approvals from a signed-in session (or passkey); the runner verifies the signature against the hub key it pinned when joining. Agents get a cleaned environment and are kept out of Gatehouse's folder.
4. **One organisation can never see another.** Each organisation has its own database file. A request gets a handle to one only after membership is checked. No query takes an organisation id from the client except to pick among the person's own.
5. **No command goes through a shell with untrusted text in it.** Task titles, prompts and branch names are data. Checks are commands the project owner wrote, run from the base branch's settings.
6. **Plain words.** Every message says what happened and what to do next. No jargon a newcomer would not know.

## Task states

`queued -> working <-> waiting -> checking -> review -> ready -> merging -> merged`. A failed check or a high finding goes back to `working` automatically (3 times at most) with the output given to the agent, then stops at `ready` with the failure shown. A person can send it back with a note. `failed` and `stopped` can be retried.

A hunt goes `queued -> working -> found`; it can fail or be stopped, and go on from any of those ends.

## Bug hunts (`internal/engine/hunt.go`)

A hunt is a task with `hunt: {minutes, usd}` and mode `hunt`, which older machines refuse. It changes nothing and never merges.

- **Look.** One agent per area, all at once, in read-only copies of one pinned commit. Each hands in at most 8 finds a round, is told what is known already, and goes on while it brings something new.
- **Check.** Another agent, of another make when one here works in a sandbox, gets up to 4 finds and tries to show that they are wrong. For a true one it writes a small test in `gatehouse-proof/<id>/` that fails because of the bug.
- **Prove.** Gatehouse runs that test itself, twice, in a fresh copy inside its own fence (`agent.Fenced`: no network, no sockets in the file system, nothing writable but the copy, secrets and Gatehouse's folder out of sight). Only if it fails with the words the checker named is the bug `proven`. Anything else that is true is `likely`, with the reason. No fence on this machine: nothing is proven.
- **Limits.** 60% of the time and money goes into looking, the rest into checking. An agent that nears its share is told to hand in what it has. What is left when the limit is reached, or when the checker breaks down, stays `new`, and a person can let the hunt go on with as much again.
- **Fix.** `POST /api/tasks/{id}/fix` starts an ordinary task per bug. The hub puts the bug's test in the task; the runner adds it to the checks as "the bug is gone", so the change cannot merge while the bug is there.

## Files on the machine

State is in `$GATEHOUSE_HOME`, else the OS's usual place (`~/.local/state/gatehouse`, `~/Library/Application Support/gatehouse`, `%LOCALAPPDATA%\gatehouse`), mode 0700. `runner.db`, `hub/control.db`, `hub/orgs/<id>.db`, `worktrees/<task>`, `gates/<task>.git` (the gate's own copy of what an agent committed; nothing in the agent's git folder is trusted). Databases are SQLite (`modernc.org/sqlite`), WAL, `synchronous=FULL` for the runner log. Branches are `gatehouse/<short-task-id>-<slug>`. A project may commit `.gatehouse.json`: `{"checks":[{"name","command"}],"base":"main","merge":"local|pull_request","review":"auto|none"}`. Without it, checks are detected.

## HTTP API (JSON; page and phone use only this)

Errors: `{"error":"plain words","code":"short_code"}`. Cookie session `gh_session` (HttpOnly, SameSite=Lax, Secure off localhost). Every write needs header `X-Gatehouse: 1` and a same-origin `Origin`. Active organisation: header `X-Org: <id>`, else the person's first.

| Call | Does |
|---|---|
| `GET /api/me` | `{user, org, orgs[], role, mode: "local"or"team", plan, features}`; 401 when signed out |
| `POST /api/signup` `{name,email,password,org_name}` · `POST /api/login` `{email,password}` · `POST /api/logout` | |
| `GET /open?token=` | one-time local sign-in used by `gatehouse up`; also `/invite?token=` |
| `/api/passkeys/*` | register and use passkeys |
| `GET /api/state` | `{tasks: TaskView[], projects, runners, seq}`: everything the board needs |
| `GET /api/stream?after=N` | server-sent events: `event: change`, `id: N`, `data: {event: Event, task: TaskView}`; resumes with Last-Event-ID |
| `POST /api/tasks` TaskSpec without id | `TaskView` |
| `GET /api/tasks/{id}` | `{task: TaskView, events: Event[]}` |
| `GET /api/tasks/{id}/bugs` · `POST /api/tasks/{id}/fix` `{bugs: [ids], mode}` | what a hunt found, with everything about each; start a fix for some |
| `GET /api/tasks/{id}/diff` | `{head, base, files:[{path, old_path, status, added, removed, patch}], truncated}` (fetched live from the runner) |
| `POST /api/tasks/{id}/message` `{text}` · `/stop` · `/retry` · `/sendback` `{text}` | |
| `POST /api/tasks/{id}/approve` `{head, override?}` | 409 `head_moved` when stale |
| `POST /api/asks/{id}` `{choice, text?}` | |
| `GET /api/projects` · `POST /api/projects` `{runner, path}` | |
| `GET /api/runners` · `POST /api/runners/code` | join code, single use, 10 minutes |
| `GET /api/members` · `POST /api/invites` `{email,role}` · `PATCH/DELETE /api/members/{id}` | |
| `GET /api/record?after=&task=` · `GET /api/record.csv` | who asked, answered, approved, overrode, merged |
| `GET /api/billing` · `POST /api/billing/checkout` · `/portal` · `POST /api/billing/webhook` | |
| `GET /api/history?q=` | imported conversations and tasks |
| `POST /api/push/subscribe` | phone notifications (Web Push) |

`TaskView`: `{id, title, prompt, project, project_name, runner, agent, model, base, state, reason, head, asks: Ask[], checks: CheckResult[] (current head only), review: ReviewResult|null, approval: {user, at, head}|null, can_approve: bool, blockers: string[], usage: UsageData, last_text, tries, merge: MergeResult|null, created_by, created_at, updated_at}`

Roles: `owner` (everything, billing), `admin` (members, machines), `member` (start, answer, approve), `viewer` (look only). An organisation can require that the approver is not the person who started the task, and that approvals use a passkey.

Runner calls (Bearer runner token, scoped to one organisation): `POST /runner/join {code, info}` gives `{runner, token, hub_key}`; `POST /runner/events {events}` gives `{have: seq}`; `GET /runner/commands?wait=25` long poll gives `{commands}`; `POST /runner/claim {ids}` gives `{stand}`, which of these commands still stand, and is asked for every batch before acting on it; `POST /runner/claim {merge}` with the id in the proof gives `{stand: [id]}` or `{stand: []}`, and is asked right before every merge, also after a restart; `POST /runner/ack {ids}`; `POST /runner/reply/{command}` answers live requests such as `diff.get`.

## Settled details

- `up` and `serve` take `--port N`, `--no-open`; `serve` also `--url https://...` (its public address) and `--listen ADDR`. Both print one line with the address. `up` prints the one-time `http://127.0.0.1:PORT/open?token=...` on stdout, valid once and for 10 minutes; running `up` again while it is running prints a fresh one.
- `up` is one process (hub and runner together). `gatehouse join URL CODE` joins and stays in the foreground; `gatehouse join` with nothing after it carries on with the saved connection after a restart.
- `gatehouse up [PATH...]` adds each folder as a project; `POST /api/projects {runner, path}` does the same from the page.
- The `command` agent's program comes only from the machine it runs on, never from the page, the hub or the repo: env `GATEHOUSE_COMMAND_AGENT` (split into words, no shell). It runs in the task's copy with the prompt on stdin's first line as JSON `{"prompt","mode","model","resume"}`. Its stdout is shown as text, except lines that are JSON objects of the shape `{"ask":{...core.Ask}}` (answer comes back on stdin as one JSON line, core.Answer), `{"tool":{...}}`, `{"usage":{...}}`, `{"session":"..."}`. Exit 0 = finished.
- Reviewer answer, any brand: the last JSON object in its final words, `{"complete":true,"summary":"...","findings":[{file,line,severity,text}]}`. No such object, or a crash, means the review is incomplete: never a pass.
- `demo` makes one small, true change (adds or extends a short text file), always asks exactly one permission question, and as reviewer returns a clean complete review. Words in the prompt steer it for tests: `[demo:slow]`, `[demo:fail]`, `[demo:bad-check]`, `[demo:finding]`, `[demo:no-ask]`.
- Sign-up on a team hub is open and each new person gets their own organisation; `serve --signup invite` closes it. `POST /api/invites` returns `{link}` (and sends nothing). The link opens the page, which calls `POST /api/invites/accept {token, name?, password?}` (signed-in people send only the token).
- Organisation settings: `GET/PATCH /api/org` `{name, other_approver, passkey_approvals}` (owner and admin).
- `TaskView.can_override: bool`: a person may approve right now by writing a reason. The hub works it out; the page never guesses gate rules.
- Bundled typeface: Barlow (SIL Open Font License), licence file beside it and named in NOTICE. No other font.
- In `up`, `GET /open?token=` redirects to `/#key=...`; writes send that key as `X-Gatehouse` instead of `1`, because browsers share cookies between ports of 127.0.0.1. Team mode keeps `X-Gatehouse: 1`.
- A task's copy never shares branches with the project, so neither the agent, the checks nor the reviewer can move the project's own branch. If the base ever holds a task's commits without a merge by the gate, the task stops and says so. Signs in the agent's own folder that it only took such commits over from the base never silence this: they turn the alarm into a blocker that names the commits and needs a written reason. Only a base that Gatehouse itself gave to the copy at the start of a turn counts without a word.
- `TaskView.quiet_since` (10 minutes without a word from a working agent) and `offline` (its machine is away for 1 minute) count as needing a person.
- In `up`, the page key is needed on reads as well as writes.
- A new hub is claimed with a one-time setup link that `serve` prints at first start, never by whoever arrives first.
- One home per organisation on a machine (`join/<org id>`): nothing from one organisation is ever stored beside or sent to another. A machine that joins the same organisation again keeps its id by proving it holds the secret made at its first join.
- Passwords: change with the old one or a passkey; reset by a one-time link made on the hub machine, or by an owner or admin only for someone in no other organisation.
- A changed file that cannot be shown to the approver is a blocker.
- Calls added after review: `GET /api/tasks/{id}?after=N` (events after a place, with `last` and `more`), `POST /api/me/password`, `POST /api/members/{id}/reset`, `POST /api/reset`; `TaskView.unseen` (files that could not be shown), member `can_reset`; `/runner/join` also takes `peek`, `secret` and returns `org`, `org_name`.
- An approval only merges with leave the hub gives on the live connection, right before the merge. Any later press on the task, disconnecting the machine, removing the approver, news that the task moved on, or restoring a backup withdraws it. The hub's one writer decides which came first. No answer means no merge: the task stays in merging and asks again. Once leave was given, the record says of a disconnected machine that the change may still be merged, never that the approval was cancelled.
- Stop also withdraws answers the machine has not acted on. Sending back does not, because the agent still waits for its answer.
- `GET /api/tasks/{id}` gives `{task, events, first, last, more, later}`: the newest events, oldest of them first, about 1.5 MB and at most 1000 of them, but at least one. `?before=N` gives the page before place N (ask with `first`), `?after=N` the page after it (ask with `last`). `more`: there are earlier ones (with `after`: later ones); `later`: there are newer ones. Never judge by the number of events.
- Of what an agent said and did in one task (`agent.text`, `agent.tool`) the hub keeps the first 1 MB and the newest 4 to 5 MB. One event of kind `agent.cut` with `{bytes, pieces}` stands where the middle was, under the id of the first event taken out; its numbers grow. No other kind of event is ever taken out this way.
- No answer to a page is built whole in memory. What is on its way to readers may take 24 MB for one organisation and 96 MB for the hub; who has to wait longer than 20 seconds is told to try again (503 `busy`). An answer that breaks off closes the connection, so it never looks whole. Record pages and waiting commands also end at about 1.5 MB; the record's CSV is written a part at a time.
- The live stream sends `reload` to a page more than 1.5 MB or 3000 events behind; it then opens the stream again from the `seq` of `/api/state` and asks `?after=` for what it missed of the open task. If that was cut meanwhile, the `agent.cut` can stand before the place it asks from. While it catches up, only the last event of each task carries the task. What an agent said in more than 4 KB comes without `data` for tasks that are not in focus.
- The hub cuts events over 1 MB and says so in the text; cut lists end with "and N more". A `task.state` without a known state shows the task as failed, with "Press Try again."
