# Moving in from another tool

```sh
gatehouse import                        # shows what is on this computer
gatehouse import SOURCE [FOLDER or FILE]  # shows what would move, asks, then copies it
```

It only reads the other tool's files. Afterwards it reads everything back and compares it item by item, so the last line
tells you whether all of it arrived. Running it again is safe: only new or changed items are added. A long history can
take a few minutes, and a copy of the other tool's database needs that much free disk space for a moment.

| SOURCE | What moves | Good to know |
|---|---|---|
| `conductor` | projects, scripts, settings, every chat, workspaces with their branch, notes and review comments | Mac only. For cloud workspaces, first choose *Transfer to local* there. Its *Export data* file cannot be read. |
| `vibe-kanban` | projects, scripts, tasks, workspaces, conversations, saved texts | Versions since August 2025, or give the zip file you exported from the website. |
| `claude`, `codex` | every conversation, helpers and archived ones too; projects whose folder still exists | Their settings and sign-in stay where they are and keep working. |
| `cockpit` | todo list, handoffs, logs, status database, settings | |
| `worktrees` | each git worktree in a folder, with its branch and how many files are not committed | Give the folder. |

**What never moves**, and is named in the report each time: the values of secrets (only their names), pictures and
attached files, sign-ins, and changes that were not committed (they stay in their folder). Scripts are copied as text;
Gatehouse does not run them.

**Before you import:** conversations move exactly as they were written. If a key or password was ever pasted into a
chat, it is in there. The import goes to your own board on this computer, not to a team's.
