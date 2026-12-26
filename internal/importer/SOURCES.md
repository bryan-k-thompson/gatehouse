# Where each format fact comes from

Checked on 26 December 2026. "Sure" means a real file, the tool's own code, or its own published types were read. "Likely"
means other people's notes or tests that agree. "Unknown" means nobody published it: the reader stops or keeps the text as it is.
Pages marked (search) were seen only as search summaries, because the build machine could not open them. Nobody's code was copied.

## What is closed, closing or bought

| Tool | State today | Source | How sure |
|---|---|---|---|
| Conductor | Bought by Meta on 4 November 2026. It said its cloud would close on 20 November and the Mac app would wind down in early 2027. On 12 and 13 November it took that back. It is alive: 0.107 came out on 18 December, with local and cloud workspaces. So: **bought, not closing** | conductor.build/changelog, indiehackers.com, allthingsmuse.com, softwr.com (search). Many November articles still state the old plan | Likely. The state of the cloud for old customers was not confirmed |
| Vibe Kanban | Its company closed; announced 10 April 2026. The website's boards were to be switched off 30 days later. The local app goes on as a community project; npm has 0.1.48 (5 December 2026) | vibekanban.com/blog/shutdown (search), npm registry (read) | Sure |
| Terragon | Closed 9 February 2026; code published as a snapshot dated 16 January 2026. Everything was in its cloud. **Nothing to import**, except conversations fetched with `terry pull` while it ran: it handed them to Claude Code, so the `claude` source may find them | github.com/terragon-labs/terragon-oss README (read), npm @terragon-labs/cli README (read), dates from search | Sure that it closed. Where `terry pull` put files: likely |
| Crystal | Dropped by its maker, 26 February 2026 | search | Likely. No reader |
| Roo Code | Closed 15 May 2026 | search | Likely. No reader |
| Continue | Bought by Cursor, June 2026; hosted Hub closed 15 July 2026 | search | Likely. No reader |
| Google Jules | Takes no new work since 11 November; ends 31 December 2026. Cloud only | search | Likely. No reader |

## Conductor

No file written by Conductor itself was seen. **Try a real one before promising this to customers.**

| Fact | Source | How sure |
|---|---|---|
| The database is `~/Library/Application Support/com.conductor.app/conductor.db`, SQLite with a `-wal` file | rossng.eu/posts/2026-02-28-migrate-conductor, flaviocopes.com (search); pull request 261 of Amitgb14/conch (read) | Likely, three sources agree |
| Tables and columns of version 0.94.0: `repos`, `workspaces`, `sessions`, `session_messages`, `session_events`, `settings`, `env_vars`, `attachments`, `diff_comments` and others | A schema dump labelled "of a real Conductor 0.94.0", in the public repository OrchestratorInc/agent-orchestrator, commit a05f130 (read). The tests also run on that dump | Likely: one source, detailed |
| Versions after 0.94 (0.107 is current) | none | **Unknown.** The reader looks at the tables it finds and stops with their names when the ones it needs are gone |
| `session_messages.content` is plain text for a person and one Claude Code JSON record for the agent; `sent_at` is empty for a message that is waiting; `is_hidden` marks a deleted chat | tests in the same repository; issue 512 and pull request 546 of jahala/conducted, made from a real copy with 359 chats (read) | Likely, two sources agree |
| `session_events` holds newer chats and began partway through some old ones; event types `userMessage`, `agent` (with `rawPayload`), `sessionHarness`, `checkpointCreated` | same two | Likely |
| Codex chats hold what the Codex SDK prints (`item.completed` and so on) | event types: npm @openai/codex-sdk 0.180.0 (read). That Conductor stores them this way: the tests above | Likely |
| Other agents inside Conductor (Cursor, Muse and others) | none | **Unknown.** Kept whole as "output" |
| Settings in a project: `conductor.json` (old), `.conductor/settings.toml` and `settings.local.toml` (new); personal ones in `~/.conductor/settings.toml` | docs.conductor.build/core/conductor-json and /guides/how-to-run (search) | Sure |
| Worktrees: `~/conductor/workspaces/<project>/<name>`, older `<project>/.conductor/<name>`; `storage_version` 1 has its checkout in `.main` | issue 1057 of bridge-harness, agent-orchestrator pull request 8059 (read) | Likely |
| The archive from Settings, Account, Export data | none | **Unknown.** The reader refuses it and says what to do instead |

## Vibe Kanban

Read from its own code and database steps (github.com/BloopAI/vibe-kanban, main, Apache 2.0). No database from a real user was
seen, but the tests also run on the schema its own 76 steps produce.

| Fact | Source | How sure |
|---|---|---|
| `db.v2.sqlite` in `~/Library/Application Support/ai.bloop.vibe-kanban`, `~/.local/share/vibe-kanban` or `%APPDATA%\bloop\vibe-kanban\data`. The first versions used `db.sqlite` | crates/utils/src/assets.rs, crates/db/src/lib.rs (read); `db.sqlite` from search | Sure; `db.sqlite` likely |
| Tables, all versions from August 2025: `task_attempts` became `workspaces` and `sessions`; `executor_sessions` became `coding_agent_turns` | crates/db/migrations (read) | Sure |
| Before 30 July 2025, runs were stored without their prompt, and the tool itself deleted them on update | migration 20250730000000 (read) | Sure. Those versions are refused |
| Output of a run: `sessions/<first 2 letters>/<session>/processes/<run>.jsonl`, before that the table `execution_process_logs`. Lines are `{"Stdout":"…"}` pieces of what the agent printed | crates/utils/src/execution_logs.rs, log_msg.rs (read) | Sure |
| What Claude Code prints inside that | its own record format, see below | Sure |
| What Codex, Gemini and others print inside that | not looked up | **Unknown.** Kept as printed |
| Website export: zip with `issues.csv`, `projects.csv`, `users.csv`, `attachments.csv` and files | crates/remote/src/routes/export.rs (read) | Sure |

## Claude Code

Sure: read from this machine's own files (`~/.claude/projects/<folder>/<session>.jsonl`, helpers in `<session>/subagents/`, long
output in `<session>/tool-results/`). The format is not promised by its maker and new kinds of line appear often, so every kind
the reader does not use is named and counted in the report.

## Codex

`~/.codex/sessions/YYYY/MM/DD/rollout-….jsonl`, `archived_sessions/`, packed to `.jsonl.zst` when they get old, optional
`session_index.jsonl` with names.

- Sure: the kinds of record and their fields, and the packing, from Codex's own published code (github.com/openai/codex, main,
  codex-rs/protocol/src/protocol.rs and models.rs, rollout/src/compression.rs, read).
- Likely: that the same words can appear twice, the names file and the oldest layout, from a guide checked by its author on
  about 2,600 real files of versions 0.142 to 0.149 (github.com/daymade/claude-code-skills, codex_rollout_format.md, read).
- **No real Codex file was seen here**: Codex 0.180 writes none until someone signs in. Try one before promising this.

## Cockpit

Sure: read from the code that writes the files (todo list, handoffs, event log, `history/*.jsonl`, `status.db` table `sessions`,
`.claude/cockpit.json`), and tried on a todo list and event log written by that code. No long-used state folder was seen.

## Git worktrees

Sure: only git's own commands are used.
