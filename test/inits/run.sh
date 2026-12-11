#!/bin/sh
# Checks wa sync under other init systems, each as PID 1 of an Alpine
# container with a fake wacli: wa starting it by itself, then
# "wa sync --install" (which writes the files in contrib/), the service at
# work, and "wa sync --uninstall".
# Usage: test/inits/run.sh [openrc] [runit] [s6] [dinit]   (default: all)
# Needs podman or docker (ENGINE=… to choose) and Go.
set -eu
cd "$(dirname "$0")/../.."
ENGINE=${ENGINE:-$(command -v podman || command -v docker)}
# /run is a fresh tmpfs at every boot, as on a real machine, so that a
# restarted container boots like a rebooted computer. podman would mount it
# by itself for /sbin/init (and only for that); docker never does, so say it
# for both and turn podman's own handling off.
RUNFLAGS="--tmpfs /run"
case $(basename "$ENGINE") in podman) RUNFLAGS="$RUNFLAGS --systemd=false" ;; esac
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

CGO_ENABLED=0 go build -trimpath -o "$work/wa" ./cmd/wa
cp test/inits/fake-wacli test/inits/check.sh "$work/"

failed=""
for init in ${*:-openrc runit s6 dinit}; do
	case $init in
	openrc)
		pkgs=openrc
		setup='sed -i "s/^#rc_sys=\"\"/rc_sys=\"docker\"/" /etc/rc.conf &&
			echo "rc_provide=\"loopback net\"" >> /etc/rc.conf &&
			sed -i "/getty/d" /etc/inittab'
		cmd='["/sbin/init"]'
		stop='rc-service wa-sync stop' start='rc-service wa-sync start' ;;
	runit)
		pkgs=runit
		setup='mkdir -p /etc/sv /etc/service'
		cmd='["runsvdir", "-P", "/etc/service"]'
		stop='sv down /etc/service/wa-sync' start='sv up /etc/service/wa-sync' ;;
	s6)
		pkgs=s6
		setup='mkdir -p /etc/s6'
		cmd='["s6-svscan", "/etc/s6"]'
		stop='s6-svc -d /etc/s6/wa-sync' start='s6-svc -u /etc/s6/wa-sync' ;;
	dinit)
		pkgs=dinit
		# Like a dinit distribution: "dinitctl enable" adds to boot.d.
		setup='mkdir -p /etc/dinit.d/boot.d &&
			printf "type = internal\nwaits-for.d = /etc/dinit.d/boot.d\n" > /etc/dinit.d/boot'
		cmd='["dinit", "--system"]'
		stop='dinitctl stop wa-sync' start='dinitctl start wa-sync' ;;
	*) echo "unknown init: $init" >&2; exit 2 ;;
	esac
	setup=$(printf '%s' "$setup" | tr '\n\t' '  ') # one RUN line
	cat > "$work/Containerfile" <<EOC
FROM docker.io/library/alpine:3.25
RUN apk add --no-cache $pkgs && adduser -D alice
COPY wa /usr/local/bin/wa
COPY fake-wacli /usr/local/bin/wacli
COPY check.sh /check.sh
RUN $setup
CMD $cmd
EOC
	echo "== $init"
	"$ENGINE" build -q -f "$work/Containerfile" -t "wa-init-test-$init" "$work" >/dev/null
	cid=$("$ENGINE" run -d $RUNFLAGS "wa-init-test-$init")
	if "$ENGINE" exec "$cid" /bin/sh /check.sh install "$stop" "$start" &&
		"$ENGINE" restart -t 5 "$cid" >/dev/null &&
		"$ENGINE" exec "$cid" /bin/sh /check.sh boot "$stop" "$start"; then :; else
		failed="$failed $init"
		"$ENGINE" logs "$cid" 2>&1 | tail -n 20
	fi
	"$ENGINE" rm -f "$cid" >/dev/null
done
[ -z "$failed" ] && echo "all passed" || { echo "failed:$failed"; exit 1; }
