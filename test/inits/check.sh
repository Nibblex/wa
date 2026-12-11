#!/bin/sh
# Runs inside a container whose init supervises wa sync for user alice.
# Usage: check.sh STOP_COMMAND START_COMMAND
set -u
STOP=$1 START=$2
as() { su -s /bin/sh alice -c "$*"; }
syncs() { pgrep -f '(^|/)wa sync$' | tr '\n' ' '; }
wacli() { pgrep -f 'wacli sync --follow' | tr '\n' ' '; }
fail() {
	echo "FAIL: $*"
	echo "wa sync: [$(syncs)] wacli: [$(wacli)]"
	ps -o pid,ppid,user,args 2>/dev/null || ps
	tail -n 20 /var/log/wa-sync.log /var/log/wa-sync/current 2>/dev/null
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

waitfor "the init starts wa sync, which starts wacli" 'one "$(syncs)" && one "$(wacli)" && as "wa status" | grep -q "\"running\": true"'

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
echo PASS
