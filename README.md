# Gatehouse

**Your coding agents write the code. You decide what gets in.**

Give Claude or another coding agent a job. It works in its own copy of your project. Then your tests run, a second agent
reads the change, and it waits for you. Nothing is merged until all three agree.

[![A real job in Gatehouse, from request to merged](docs/media/demo.gif)](docs/media/demo.mp4)

*A real job. This picture is sped up; [the one-minute video](docs/media/demo.mp4) is at real speed.*

## Why

Coding agents write changes faster than anyone can read them, and the agent that wrote a change is often the only one
that checked it. Gatehouse puts a gate between the agent and your main branch. Three things open it:

1. **Your checks pass**, on the exact version that would be merged.
2. **A second agent reads the change.** It can be another make, such as Codex for Claude's work.
3. **You approve.** An unfinished review never counts as a pass, and a failed check goes back to the agent by itself.
You can overrule a check or the second agent, but only with a written reason, which is kept in the record.

![The gate: checks passed, second look passed, only your approval is missing](docs/media/ready.png)

## Try it

You need Linux, git and [Go](https://go.dev/dl/) 1.27 or newer.

```sh
git clone https://github.com/bryan-k-thompson/gatehouse
cd gatehouse
go build -o gatehouse ./cmd/gatehouse
cd /path/to/your/project
/path/to/gatehouse/gatehouse
```

Your browser opens with the board. No agent account? Pick **Demo**: it makes one small, harmless change, so you can see
every step. More in the [guide](docs/README.md).

## Decisions worth a look

- **Approval belongs to one commit.** It is signed for that commit on that computer. Change one line afterwards and it no
  longer counts.
- **An agent can't pick its own checks.** Which checks run is read from your main branch, never from the change.
- **Write it down first, then act.** Every event is on disk before anything uses it. One test kills the program at random
  moments, again and again, and looks for lost work and for anything merged without the gate.
- **The agent never shares your branches.** It works in a separate copy, and Gatehouse trusts nothing in that copy's git
  folder.
- **One file to install.** Go, SQLite and a plain JavaScript page inside one program. No build step for the page.

[DESIGN.md](DESIGN.md) has the whole picture.

## What it does not do

- It is not a prison for hostile code. Agents run as you. [What it protects, and what gets past it](docs/security.md)
  says exactly where the limits are.
- A second agent still misses things. That is why the last step is a person.
- It has only been used on Linux. Mac and Windows versions build, but nobody has tried them.
- Claude has done real jobs in it, and Codex real reviews. Gemini and Grok are built in, but not yet tried with a real
  account.

## Where it came from

I ran my own work with coding agents through a system I built for myself: separate lanes for each agent, a second reviewer
and a gate before every merge. More than 1,200 merges in three months went into it. Gatehouse is what I learned there,
made small enough for someone else to pick up. I built this with specialized coding agents running in a custom
harness.

## Tests

These take several minutes.

```sh
go test ./...
node --test web/test/*.test.mjs
```

## Using this code

You are welcome to read it. There is no license yet, so please don't copy or reuse it without asking me first.
