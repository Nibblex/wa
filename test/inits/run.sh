#!/bin/sh
# Checks wa sync under other init systems, each as PID 1 of an Alpine
# container, with the service files in contrib/ and a fake wacli.
# Usage: test/inits/run.sh [openrc] [runit] [s6] [dinit]   (default: all)
# Needs podman or docker (ENGINE=… to choose) and Go.
set -eu
cd "$(dirname "$0")/../.."
ENGINE=${ENGINE:-$(command -v podman || command -v docker)}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

CGO_ENABLED=0 go build -trimpath -o "$work/wa" ./cmd/wa
cp test/inits/fake-wacli test/inits/check.sh "$work/"
cp -r contrib "$work/contrib"

failed=""
for init in ${*:-openrc runit s6 dinit}; do
	case $init in
	openrc)
		pkgs=openrc
		setup='sed -i "s/^#rc_sys=\"\"/rc_sys=\"docker\"/" /etc/rc.conf &&
			echo "rc_provide=\"loopback net\"" >> /etc/rc.conf &&
			sed -i "/getty/d" /etc/inittab &&
			install -m755 /contrib/openrc/wa-sync /etc/init.d/wa-sync &&
			echo WA_SYNC_USER=alice > /etc/conf.d/wa-sync &&
			rc-update add wa-sync default'
		cmd='["/sbin/init"]'
		stop='rc-service wa-sync stop' start='rc-service wa-sync start' ;;
	runit)
		pkgs=runit
		setup='mkdir -p /etc/sv /etc/service && cp -r /contrib/runit/wa-sync /etc/sv/ &&
			ln -s /etc/sv/wa-sync /etc/service/wa-sync'
		cmd='["runsvdir", "-P", "/etc/service"]'
		stop='sv down /etc/service/wa-sync' start='sv up /etc/service/wa-sync' ;;
	s6)
		pkgs=s6
		setup='mkdir -p /etc/s6 && cp -r /contrib/s6/wa-sync /etc/s6/'
		cmd='["s6-svscan", "/etc/s6"]'
		stop='s6-svc -d /etc/s6/wa-sync' start='s6-svc -u /etc/s6/wa-sync' ;;
	dinit)
		pkgs=dinit
		setup='mkdir -p /etc/dinit.d &&
			cp /contrib/dinit/wa-sync /contrib/dinit/wa-sync.env /etc/dinit.d/ &&
			printf "type = internal\nwaits-for = wa-sync\n" > /etc/dinit.d/boot'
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
COPY contrib /contrib
RUN $setup
CMD $cmd
EOC
	echo "== $init"
	"$ENGINE" build -q -f "$work/Containerfile" -t "wa-init-test-$init" "$work" >/dev/null
	cid=$("$ENGINE" run -d "wa-init-test-$init")
	if "$ENGINE" exec "$cid" /bin/sh /check.sh "$stop" "$start"; then :; else
		failed="$failed $init"
		"$ENGINE" logs "$cid" 2>&1 | tail -n 20
	fi
	"$ENGINE" rm -f "$cid" >/dev/null
done
[ -z "$failed" ] && echo "all passed" || { echo "failed:$failed"; exit 1; }
