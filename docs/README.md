# Gatehouse

Give a coding agent a job. Watch it, answer its questions, see that the checks passed and that a second agent read the
change. Press Approve, and it is merged. Works with Claude, Codex, Gemini and Grok, on your own computer.

## Start (about 2 minutes)

**1. Install.** One program, for your account only. No administrator rights.
There is no release to download yet, so for now build it as the [front page](../README.md#try-it) says.

```sh
curl -fsSL @URL@/latest/download/install.sh | sh          # Mac and Linux
```
```powershell
irm @URL@/latest/download/install.ps1 | iex               # Windows, in PowerShell
```

**2. Open it in your project.**

```sh
cd your-project
gatehouse
```

Your browser opens, signed in. If something is missing (git, a first commit, a coding agent), Gatehouse says so and
offers to fix it.

**3. Type a job and press Start.** No agent yet? The built-in demo agent does a small harmless job, so you can see every
step. When it says *ready*, look at the change and press **Approve**. It is now in your main branch.

## Every day

| You want to | Do this |
|---|---|
| Stay in the terminal | `gatehouse run "fix the typo on the start page"` |
| See what is going on | `gatehouse status` |
| Find out why something does not work | `gatehouse doctor` |
| Move in from another tool | `gatehouse import` ([how](importing.md)) |
| Work as a team, answer from your phone | `gatehouse serve` ([how](self-host.md)) |
| Get the newest version, or remove it | `gatehouse update`, `gatehouse uninstall` |

## Good to know

- Each job gets its own copy of the project. Your files change only when you approve.
- Checks are found by themselves (your test command, for example). To choose them, commit a `.gatehouse.json`:
  `{"checks":[{"name":"tests","command":"npm test"}],"base":"main"}`
- Close the window or lose power: the work carries on next time.
- Everything stays on your computer. What an agent is told goes to that agent's maker, as when you use it directly.
- An agent runs with your account's rights. What Gatehouse does and does not protect you from: [security](security.md).
