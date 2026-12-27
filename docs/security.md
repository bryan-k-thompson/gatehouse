# What Gatehouse protects, and what it does not

In one line: Gatehouse stops mistakes, sloppy agents and people on the network. On your own computer it cannot stop a
program that is *trying* to cheat, because agents run as you. If you need that, see "The strong setup" below.

## What holds

- **Nothing merges by itself.** The commit that is merged is exactly the one that passed the checks, was reviewed, and
  that a person approved. If it changes afterwards, the approval no longer counts.
- **An agent cannot choose its own checks.** Which commands run is read from your main branch, not from the change. It
  can still weaken a test itself. You see that in the change, so look at changed tests.
- **An approval is signed.** The hub signs it for one commit on one computer. That computer checks the signature against
  the key it saved when it joined, so a stolen connection or a changed message cannot approve.
- **Organisations are apart.** Each has its own database file on the hub, and its own folder on every computer that
  works for it. A project folder in use for one team, or one inside or around it, cannot be added for another. The hub
  never runs code.
- **A page you visit cannot use your board.** Requests from other sites, and other names for your computer, are refused.
- **A computer you connect to a team** does what that team's members ask: they can start agents in the projects you
  added. Join only teams you would give a shell to.

## Can an agent approve its own work?

The agent runs with your account's rights, like any program you start. This is what is in its way:

1. `gatehouse` hands a sign-in only to a program that no agent started. It asks the system who is calling and follows
   the chain of parents. On Linux a program that detaches itself is still recognised.
2. In the terminal, an approval is read from the real keyboard, never from a pipe, a script or `--yes`; keys pressed
   before the question do not count; and terminals that belong to a coding agent are refused.
3. Commands that name Gatehouse's folder are refused, and commands that reach outside the task's own copy, such as a
   `git merge` in your folder, are put to you first, marked as dangerous. How far that goes depends on the agent (below).
4. Each approval is in the record with who, when and how.

### What each agent is held to

Tried on Linux only; on a Mac and on Windows none of this has been proved. Only Claude was tried signed in; the others
were the real programs with a pretend model behind them.

| Agent | Gatehouse's folder, and writing outside its copy |
|---|---|
| Claude on *auto*, sandbox working | The system's sandbox stops commands and scripts, also by a roundabout way. |
| Codex, sandbox working | The same, and for reading Gatehouse's folder also on *ask*. Without a sandbox: not proved. |
| Claude otherwise, Gemini, Grok | Rules only: a command that names the folder is refused. A link, a wildcard or a script gets past the rule, and then only your answer to its question stops it. On *auto* without a sandbox the project's own check commands run without a question. |
| Your own agent (`GATEHOUSE_COMMAND_AGENT`) | Nothing. |

`gatehouse doctor` says when a sandbox could be switched on.

**Your yes counts for everything a command does.** A yes to a script covers whatever the script does. Claude and Codex
may ask to leave their sandbox; a yes to that lets the command out. Gemini and Grok have no sandbox, so there a yes runs
the command with all your rights.

### What gets past it

- Reading Gatehouse's own files. They are private to your account, and the agent *is* your account. With the hub's key
  from your disk, an approval can be forged.
- Going through something that already ran before Gatehouse and that listens to you: typing into your open `tmux` or
  `screen`, `ssh` to your own computer, a timer job, a container service.
- Reading the browser's saved sign-in, or driving your browser.
- On a Mac, a program that detaches itself completely. On Windows, one whose parent has ended. Neither is recognised.
- Not asking at all, and moving your main branch itself. That is noticed afterwards, not prevented:
  - When commits made in the task's copy land on main without an approval, Gatehouse stops the task and says so.
  - When main gained commits that the agent has too, and they look as if it only took them over from main, the task goes
    on. The page names them ("The branch main gained 2 commits while this ran that the agent has too") and approving
    needs a written reason. Check that a person put them there: the agent can fake where they came from.
  - Nothing is said when the same change gets there as another commit (squashed, picked or typed in again), or when the
    agent wipes its git's log and leaves the commit out of its own work.

So on one computer, treat Approve as a seat belt, not a lock. Keep agents on **ask** instead of **auto** in projects you
do not trust, and read the commands you allow.

## Your own folder

A local merge changes the files in your project's folder. Gatehouse does not start one over unsaved changes of yours in
the same files. When git is stopped in the middle of a merge, Gatehouse puts the right version of each file in place and
deletes only what git holds an exact copy of. Whatever else was there it moves to `kept/<date-id>/` in Gatehouse's home
folder, with a `list.txt`, and the task's page says so. Gatehouse never removes these files, so delete them yourself when
you no longer need them. Three things it cannot prevent:

- Text you save in the instant while git itself is still writing that file can be overwritten, as with git alone.
- Text a program writes through a file it already had open, just after Gatehouse replaced that file, can be lost.
- A file you delete while a merge is being put right can come back.

## What the Danger mark means

Danger means a command could do harm that is hard to undo or that reaches beyond the task. It deletes, changes or reads
things outside the task's own copy; opens files that look like passwords or keys, or prints environment variables or
stored secrets; pushes, publishes or changes something online; wipes data, such as a database or a container's volume;
changes your computer; or hides what it does. Ordinary work in the copy is not marked: editing, testing, git, installing
what the project needs, and looking things up.

The mark comes from reading the command, so it can be wrong. In our own test of 406 commands written before looking at
the final rules, about 1 in 11 harmful commands was not marked and about 1 in 14 ordinary ones was. Danger is a help, not
a guarantee. That test came before the last fixes to the rules, and nobody has measured them since.

On *auto*, no mark is not enough for Claude: a command runs without a question only in a working sandbox and only when
every program in it, and what that program is told to do, is known as ordinary. Remote services, unknown tools,
downloads, code written on the command line and scripts named for publishing ask. The project's own check commands run
without a question, unless they are marked.

Python and Node written on the command line are the exception: they run without a question when Gatehouse can read all of
the code and finds nothing in it that reaches outside the copy, starts something that would ask, or hides what it does.
That gives the agent nothing new, because it may already save the same code in a file of the copy and start it. As there,
the sandbox is what holds. Without a sandbox, and on *ask*, it asks.

Beside a command you may see what the agent says it is for. Those are its own words, not a finding of Gatehouse, and they
are left out where a command is marked as dangerous. Judge by the command itself.

Plain looks at files of the copy run without a question on *ask* as well. A look asks when the file's name is only worked
out by another command, when the name looks like it holds passwords or keys, and when the file lies outside the copy and
is not part of an installed program or its documentation. A secret in a file with an ordinary name is not recognised.

Codex on *auto* runs commands in its own sandbox without asking Gatehouse first, so there the sandbox is what holds.

## Checks run what the agent wrote

Checks run in a throwaway copy of the project, but with your account's rights and without a sandbox: they need package
caches, databases, browsers and containers, which a sandbox would break. So an agent that is itself in a sandbox can get
code run outside it, by writing it into a test, before you have seen the change.

- **On your own board**, environment variables whose *name* looks secret (`..._TOKEN`, `..._KEY`, `PASSWORD` and the
  like), and addresses with a password in them, are not passed on to checks. A secret in a variable with an ordinary name
  is.
- **On a computer that works for a team**, checks get only a basic list: paths, language, proxies, and where build tools
  are.
- `--pass-env NAME` (for `gatehouse` and for `gatehouse join`) lets one more through, also a secret. It is remembered,
  for each team apart; only the name is kept. `--no-pass-env NAME` takes it back, and `gatehouse doctor` lists them.
- Values that look secret, and those you pass by name, show as `[hidden]` in the check results that go to the board. Values
  under 8 characters, and a secret that a check reads from a file, do not.
- Agents get the same as checks, plus the variables for their own sign-in. One difference: a variable whose name looks
  secret never reaches an agent, also not when you pass it by name.
- Checks can read every file you can: saved sign-ins, and Gatehouse's own folder. So the lists above stop accidents, not
  code that sets out to look. A computer that works for a team should do so under its own user, with nothing private in it.

If you do not accept that, use point 4 of the strong setup.

The tests that prove a bug in a hunt are different: an agent wrote those and Gatehouse starts them without anybody reading
them first, so they run sealed off, with bubblewrap on Linux and not at all elsewhere. They have no network, can write
only in their own throwaway copy, and do not see your usual places for passwords and keys, the agents' sign-ins or
Gatehouse's folder. They can read your other files, and what they print goes to the board. Before that, the project's own
install step runs in the copy as it does for checks, without a seal.

## The strong setup

Each of these closes real gaps. With 1 to 4 together, an agent has no key, no password that is enough, and no right to merge.

1. **Put the hub on another computer** (`gatehouse serve`). The signing key is then out of any agent's reach.
2. **Require passkeys for approvals.** Each one then needs your finger or face on your own device, which an agent does
   not have, even with your password.
3. **Merge through your code host, with a protected branch.** Set `"merge":"pull_request"`, and do not give the agent's
   computer an account that may push to that branch.
4. **Run agents as a separate user or in a virtual machine.** `gatehouse join` works the same there, and your own files
   and keys stay out of reach.
5. **Require that the approver is not the person who started the job**, in the organisation's settings.

## What leaves your computer

- What an agent reads goes to its maker, under your own account with them.
- With a team hub: titles, prompts, what the agent says, check results and approvals are stored there. Code is not
  stored; a change is fetched when someone looks at it.
- `gatehouse update` asks the download address for the newest version, only when you run it.
- If you switch on notifications, each goes through your browser maker's push service, encrypted so that it cannot be
  read there.
- With payments switched on, a team hub talks to Stripe. There is no other traffic and nothing is counted or reported.

## Downloads

The installer checks each download against a list of checksums from the same address. That catches damage, not someone
who took over the download address. `gatehouse update` also checks a signature, in releases that were signed. Builds are
repeatable: the same source gives the same bytes, so anyone can compare.

## Reporting a problem

Send it privately to @SECURITY@, not in a public issue.
