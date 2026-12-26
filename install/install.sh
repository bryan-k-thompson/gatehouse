#!/bin/sh
# Installs Gatehouse for you alone: one program in ~/.local/bin. No root, nothing else is changed except one PATH line,
# and only when it is needed. To undo: gatehouse uninstall
#
# Settings, all optional:
#   GATEHOUSE_VERSION=1.2.3       this version instead of the newest
#   GATEHOUSE_INSTALL_DIR=/path   somewhere other than ~/.local/bin
#   GATEHOUSE_NO_PATH=1           do not touch any shell settings
#   GATEHOUSE_DOWNLOAD_URL=https  another download address
set -eu
# Only shell built-ins where they will do: small systems have no awk, sed, grep or tr.

say() { printf '%s\n' "$*"; }
stop() { printf 'Gatehouse was not installed: %s\n' "$*" >&2; exit 1; }
has() { command -v "$1" >/dev/null 2>&1; }

get() { # address file
	if has curl; then
		curl -fsSL --retry 3 -o "$2" "$1"
	elif has wget; then
		wget -q -O "$2" "$1"
	else
		stop "this computer has neither curl nor wget."
	fi || stop "could not download $1. Check the internet connection and try again."
}

sum() {
	if has sha256sum; then out=$(sha256sum <"$1") && say "${out%% *}"
	elif has shasum; then out=$(shasum -a 256 <"$1") && say "${out%% *}"
	elif has openssl; then out=$(openssl dgst -sha256 <"$1") && say "${out##* }"
	else stop "there is no sha256sum, shasum or openssl here, so the download cannot be checked."
	fi
}

add_path() { # folder
	case ":$PATH:" in *":$1:"*) return ;; esac
	new_terminal=1
	[ -z "${GATEHOUSE_NO_PATH:-}" ] || return 0
	mark='# added by the Gatehouse installer'
	line="case \":\$PATH:\" in *\":$1:\"*) ;; *) export PATH=\"$1:\$PATH\" ;; esac $mark"
	shell=${SHELL:-sh}
	case "${shell##*/}" in
	zsh) files="${ZDOTDIR:-$HOME}/.zshrc" ;;
	bash)
		files="$HOME/.bashrc"
		if [ -f "$HOME/.bash_profile" ]; then files="$files
$HOME/.bash_profile"; else files="$files
$HOME/.profile"; fi ;;
	fish)
		files="${XDG_CONFIG_HOME:-$HOME/.config}/fish/config.fish"
		line="contains -- \"$1\" \$PATH; or set -gx PATH \"$1\" \$PATH $mark" ;;
	*) files="$HOME/.profile" ;;
	esac
	old_ifs=$IFS
	IFS='
'
	for f in $files; do
		case "$(cat "$f" 2>/dev/null)" in
		*"$mark"*) ;;
		*)
			mkdir -p "${f%/*}"
			if printf '\n%s\n' "$line" >>"$f"; then say "Added $1 to your PATH in $f"; fi ;;
		esac
	done
	IFS=$old_ifs
}

main() {
	base=${GATEHOUSE_DOWNLOAD_URL:-@URL@}
	base=${base%/}
	[ -n "${HOME:-}" ] || stop "HOME is not set."

	case "$(uname -s)" in
	Linux) os=linux ;;
	Darwin) os=darwin ;;
	MINGW* | MSYS* | CYGWIN*) stop "on Windows, use PowerShell instead: irm $base/latest/download/install.ps1 | iex" ;;
	*) stop "there is no version for $(uname -s) yet." ;;
	esac
	case "$(uname -m)" in
	x86_64 | amd64) arch=amd64 ;;
	aarch64 | arm64) arch=arm64 ;;
	*) stop "there is no version for $(uname -m) processors, only for 64-bit Intel/AMD and ARM." ;;
	esac
	# A terminal running under Rosetta says x86_64 on an Apple chip.
	if [ "$os/$arch" = darwin/amd64 ] && [ "$(sysctl -n sysctl.proc_translated 2>/dev/null || true)" = 1 ]; then arch=arm64; fi
	# A 32-bit system can sit on a 64-bit kernel.
	if [ "$os" = linux ] && has getconf && [ "$(getconf LONG_BIT 2>/dev/null || echo 64)" = 32 ]; then stop "this is a 32-bit system."; fi

	tmp=$(mktemp -d) || stop "could not make a temporary folder."
	trap 'rm -rf "$tmp"' EXIT
	trap 'exit 130' INT TERM HUP

	version=${GATEHOUSE_VERSION:-}
	if [ -z "$version" ]; then
		get "$base/latest/download/version.txt" "$tmp/version"
		read -r version <"$tmp/version" || true
	fi
	version=${version#v}
	case "$version" in '' | *[!0-9A-Za-z.-]*) stop "the download address did not give a version number." ;; esac

	file=gatehouse_${version}_${os}_${arch}
	if has tar && has gzip; then file=$file.tar.gz; fi
	say "Downloading Gatehouse $version for $os/$arch"
	get "$base/download/v$version/checksums.txt" "$tmp/checksums.txt"
	get "$base/download/v$version/$file" "$tmp/$file"
	want=
	while read -r hash name; do
		if [ "${name#\*}" = "$file" ]; then want=$hash; fi
	done <"$tmp/checksums.txt"
	[ -n "$want" ] || stop "$file is not in the list of checksums."
	[ "$(sum "$tmp/$file")" = "$want" ] || stop "the download is damaged or was changed on the way (its checksum is wrong)."

	case "$file" in
	*.tar.gz) tar -xzf "$tmp/$file" -C "$tmp" gatehouse || stop "could not unpack the download." ;;
	*) mv "$tmp/$file" "$tmp/gatehouse" && chmod 755 "$tmp/gatehouse" ;;
	esac
	"$tmp/gatehouse" version >/dev/null || stop "the program does not start on this computer."

	dir=${GATEHOUSE_INSTALL_DIR:-$HOME/.local/bin}
	mkdir -p "$dir" || stop "could not make $dir."
	# Copy next to the old one, then swap, so there is never half a program.
	cp "$tmp/gatehouse" "$dir/.gatehouse.new" && chmod 755 "$dir/.gatehouse.new" && mv -f "$dir/.gatehouse.new" "$dir/gatehouse" ||
		stop "could not write in $dir."
	say "Installed $dir/gatehouse"

	new_terminal=
	add_path "$dir"
	say ""
	say "Next, go to your project's folder and start it:"
	say ""
	if [ -n "$new_terminal" ]; then say "  export PATH=\"$dir:\$PATH\"     (only in this terminal; new ones know it)"; fi
	say "  cd your-project"
	say "  gatehouse"
}

main "$@"
