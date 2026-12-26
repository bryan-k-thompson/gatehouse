#!/bin/bash
# git, with a trap: a file ctl/git-*.rule holds a pattern, before|after, and a command that runs once.
after=
for f in RUNDIR/ctl/git-*.rule; do
  [ -e "$f" ] || break
  { IFS= read -r pat; read -r when; read -r cmd; } < "$f"
  if [[ "$*" == *$pat* ]] && mv "$f" "$f.hit" 2>/dev/null; then
    if [ "$when" = before ]; then bash -c "$cmd" </dev/null >/dev/null 2>&1; [ $? = 9 ] && exit 137; else after=$cmd; fi
  fi
done
if [ -n "$after" ]; then
  if [[ "$after" == alone* ]]; then /usr/bin/git "$@" & p=$!; while kill -0 $p 2>/dev/null && [ ! -e "${after#alone }" ]; do :; done; kill -9 $p; wait $p 2>/dev/null; [ -e RUNDIR/ctl/then.sh ] && bash RUNDIR/ctl/then.sh; exit 137; fi
  if [[ "$after" == during* ]]; then /usr/bin/git "$@" & p=$!; while kill -0 $p 2>/dev/null && [ ! -e "${after#during }" ]; do :; done; kill -9 "$(cat RUNDIR/MAIN.pid)" $p; exit 137; fi
  /usr/bin/git "$@"; c=$?; bash -c "$after" </dev/null >/dev/null 2>&1; exit $c
fi
exec /usr/bin/git "$@"
