#!/bin/sh
# Runs inside a throwaway container; see installer.py. Built-ins only, as some images have no awk, grep or tr.
set -u
bad() { echo "BAD: $*"; exit 1; }
get() { if command -v curl >/dev/null; then curl -fsSL "$1"; else wget -qO- "$1"; fi; }
has() { case "$(cat "$1")" in *"$2"*) return 0 ;; esac; return 1; }
count() {
	n=0
	while read -r l; do case "$l" in *"Gatehouse installer"*) n=$((n + 1)) ;; esac; done <"$1"
	echo $n
}

export HOME="/tmp/a home" SHELL=/bin/bash
mkdir -p "$HOME"
echo 'export MINE=1' >"$HOME/.bashrc"
B="$HOME/.local/bin/gatehouse"

get "$OLD/latest/download/install.sh" >/tmp/i.sh
for from in "$BROKEN" "$UNLISTED"; do
	out=$(GATEHOUSE_DOWNLOAD_URL=$from sh /tmp/i.sh 2>&1) && bad "a bad download was installed"
	case "$out" in *"was not installed"*) ;; *) bad "$out" ;; esac
	[ ! -e "$B" ] || bad "a refused download left a program"
	[ "$(count "$HOME/.bashrc")" = 0 ] || bad "a refused download changed settings"
done

for i in 1 2; do
	GATEHOUSE_DOWNLOAD_URL=$OLD sh /tmp/i.sh >/tmp/out 2>&1 || bad "$(cat /tmp/out)"
done
[ "$(count "$HOME/.bashrc")" = 1 ] || bad "PATH lines: $(cat "$HOME/.bashrc")"
[ "$(PATH=/usr/bin:/bin sh -c '. "$HOME/.profile"; command -v gatehouse')" = "$B" ] || bad "a new terminal does not find it"

"$B" version >/tmp/v
has /tmp/v "$OLDV" || bad "version $(cat /tmp/v)"
GATEHOUSE_DOWNLOAD_URL=$BROKEN "$B" update >/tmp/out 2>&1 && bad "a broken update went in"
GATEHOUSE_DOWNLOAD_URL=$FORGED "$B" update >/tmp/out 2>&1 && bad "a forged update went in"
has /tmp/out "not signed" || bad "$(cat /tmp/out)"
"$B" version >/tmp/v
has /tmp/v "$OLDV" || bad "a refused update changed the program"
GATEHOUSE_DOWNLOAD_URL=$NEW "$B" update >/tmp/out 2>&1 || bad "$(cat /tmp/out)"
"$B" version >/tmp/v
has /tmp/v "$NEWV" || bad "after the update: $(cat /tmp/v)"
GATEHOUSE_DOWNLOAD_URL=$NEW "$B" update >/tmp/out 2>&1
has /tmp/out "newest version" || bad "$(cat /tmp/out)"

"$B" uninstall --yes >/tmp/out 2>&1 || bad "$(cat /tmp/out)"
[ ! -e "$B" ] || bad "the program is still there"
[ "$(count "$HOME/.bashrc")" = 0 ] || bad "a PATH line was left"
has "$HOME/.bashrc" "MINE=1" || bad "the person's own settings were lost"
echo GOOD
