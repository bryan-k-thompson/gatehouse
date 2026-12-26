#!/bin/sh
# Gets a fresh container ready before the clock starts: a user, and git where the case needs it.
# WHO, NEED_GIT come from run.py.
set -e
mkdir -p /opt/standin /usr/local/sbin
if ! command -v git >/dev/null; then
	# This git was built for Alpine; with Alpine's loader beside it, it runs on any Linux.
	[ -e /lib/ld-musl-x86_64.so.1 ] || {
		mkdir -p /lib
		cp /donor/ld-musl-x86_64.so.1 /lib/
	}
	cat >/opt/standin/git <<'END'
#!/bin/sh
export LD_LIBRARY_PATH=/donor/lib GIT_EXEC_PATH=/donor/core GIT_TEMPLATE_DIR=/donor/templates
exec /donor/git "$@"
END
	cat >/opt/standin/install <<'END'
#!/bin/sh
cp /opt/standin/git /usr/bin/git
for n in upload-pack receive-pack; do printf '#!/bin/sh\nexec git %s "$@"\n' $n >/usr/bin/git-$n && chmod 755 /usr/bin/git-$n; done
END
	chmod 755 /opt/standin/*
	if [ "$NEED_GIT" = 1 ]; then
		/opt/standin/install
	else
		for m in apt-get dnf yum microdnf tdnf apk pacman zypper xbps-install; do
			command -v $m >/dev/null || continue
			cat >/usr/local/sbin/$m <<'END'
#!/bin/sh
case " $* " in *" git "*) echo "(stand-in package manager: putting git in place)"; /opt/standin/install ;; esac
END
			chmod 755 /usr/local/sbin/$m
		done
	fi
fi
command -v curl >/dev/null || command -v wget >/dev/null || { echo "no curl or wget"; exit 9; }
if ! id "$WHO" >/dev/null 2>&1; then
	useradd -m "$WHO" 2>/dev/null || adduser -D "$WHO" 2>/dev/null || {
		echo "$WHO:x:1234:1234::/home/$WHO:/bin/sh" >>/etc/passwd
		echo "$WHO:x:1234:" >>/etc/group
		mkdir -p "/home/$WHO"
		chown 1234:1234 "/home/$WHO"
	}
fi
