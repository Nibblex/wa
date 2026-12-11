#!/bin/sh
# Runs as root inside a container whose PID 1 is the init system under test,
# with wa and a fake wacli in /usr/local/bin and a user alice.
# Usage: check.sh install|boot STOP_COMMAND START_COMMAND
#   install: wa starts wa sync by itself, then "wa sync --install" takes over;
#   boot (after the container restarts): the init starts it at boot, and the
#   service works until "wa sync --uninstall" removes it.
set -u
PHASE=$1 STOP=$2 START=$3
as() { su -s /bin/sh alice -c "$*"; }
syncs() { pgrep -f '(^|/)wa sync( |$)' | tr '\n' ' '; }
wacli() { pgrep -f 'wacli sync --follow' | tr '\n' ' '; }
status() { as "wa status"; }
fail() {
	echo "FAIL: $*"
	echo "wa sync: [$(syncs)] wacli: [$(wacli)]"
	ps -o pid,ppid,user,args 2>/dev/null || ps
	tail -n 20 /var/log/wa-sync.log /var/log/wa-sync/current /home/alice/.local/state/wa/sync.log 2>/dev/null
	exit 1
}
waitfor() { # DESCRIPTION CONDITION
	i=0
	until eval "$2"; do
		i=$((i + 1))
		[ "$i" -gt 300 ] && fail "timed out waiting for $1"
		sleep 0.2
	done
	echo "ok: $1"
}
one() { set -- $1; [ "$#" -eq 1 ]; }
install() {
	out=$(SUDO_USER=alice wa sync --install 2>&1) || fail "wa sync --install: $out"
	echo "$out" | grep -q 'is running (pid' || fail "wa sync --install: $out"
}

if [ "$PHASE" = install ]; then
	# Out of the box: wa starts wa sync by itself.
	as "wa auth" >/dev/null 2>&1
	waitfor "wa starts wa sync in the background" 'one "$(syncs)" && one "$(wacli)" && status | grep -q "\"autostarted\": true"'

	install
	waitfor "the service takes over from the autostarted wa sync" 'one "$(syncs)" && one "$(wacli)" && status | grep -q "\"autostarted\": false" && status | grep -q "\"running\": true"'
	echo PASS
	exit 0
fi

# boot: nobody has run wa since the restart.
waitfor "the init starts wa sync at boot" 'one "$(syncs)" && one "$(wacli)" && status | grep -q "\"autostarted\": false"'

W1=$(wacli)
out=$(as "echo '{\"op\":\"delete-for-me\",\"messages\":[{\"chat\":\"1@s.whatsapp.net\",\"id\":\"A\"}]}' | wa maint")
echo "$out" | grep -q '"done":1' && echo "$out" | grep -q '"paused":true' && echo "$out" | grep -q '"resumed":true' ||
	fail "wa maint: $out"
as 'grep -q -- "--id=A" ~/.local/state/fake-wacli/deletes' || fail "the delete did not run with the lock free"
waitfor "wa maint paused, ran and resumed wacli" 'one "$(wacli)" && [ "$(wacli)" != "$W1" ]'

W2=$(wacli)
kill -9 $W2
waitfor "wa sync restarts a crashed wacli" 'one "$(wacli)" && [ "$(wacli)" != "$W2" ]'

S1=$(syncs)
kill -9 $S1
waitfor "the init restarts a killed wa sync, and no wacli is left over" 'one "$(syncs)" && [ "$(syncs)" != "$S1" ] && one "$(wacli)"'

sh -c "$STOP" >/dev/null 2>&1
waitfor "stopping the service stops wa sync and wacli" '[ -z "$(syncs)" ] && [ -z "$(wacli)" ]'

sh -c "$START" >/dev/null 2>&1
waitfor "starting the service brings both back" 'one "$(syncs)" && one "$(wacli)"'

S2=$(syncs)
install
waitfor "installing again restarts it with the same files" 'one "$(syncs)" && [ "$(syncs)" != "$S2" ] && one "$(wacli)"'

out=$(SUDO_USER=alice wa sync --uninstall 2>&1) || fail "wa sync --uninstall: $out"
waitfor "uninstalling stops it and leaves nothing running" '[ -z "$(syncs)" ] && [ -z "$(wacli)" ]'
for f in /etc/init.d/wa-sync /etc/conf.d/wa-sync /etc/sv/wa-sync /etc/service/wa-sync /etc/s6/wa-sync /etc/dinit.d/wa-sync /etc/dinit.d/wa-sync.env /etc/dinit.d/boot.d/wa-sync; do
	[ -e "$f" ] || [ -L "$f" ] && fail "left behind: $f"
done
echo "ok: uninstalling leaves no service files"
echo PASS
