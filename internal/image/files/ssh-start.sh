#!/bin/sh
# Sets HOME to mode 0700, links the TFC default token, starts
# the SSH relay and waits up to 5 seconds for its socket. Then it runs
# `mise install` if the project dir (the working dir) has a mise config,
# or if /etc/stillsuit/mise/config.toml exists (the global tools). Last it
# runs the args after the first in its place. stillsuit passes claude and
# the claude args. The first arg says what happens if the socket does not
# show up: required exits 122, optional prints a warning and goes on. A
# failed `mise install` exits 123, or with the mise exit code when that is
# above 128 (a signal).
#
# podman creates the HOME volume with mode 0755 and has no option to
# change it.
if ! chmod 700 "$HOME"; then
    echo "stillsuit: warning: could not set $HOME to mode 0700" >&2
fi
# The link is the default team of the TFC tokens. The mount at
# /etc/stillsuit/tfc is always there.
if ! mkdir -p ~/.terraform.d || ! ln -sfn /etc/stillsuit/tfc/default.tfrc.json ~/.terraform.d/credentials.tfrc.json; then
    echo "stillsuit: warning: could not link ~/.terraform.d/credentials.tfrc.json" >&2
fi
mode=$1
shift
sock=/tmp/stillsuit-ssh/agent.sock
case "$mode" in
required | optional) ;;
*)
    echo "stillsuit: the SSH start script got $mode, want required or optional" >&2
    exit 122
    ;;
esac
/usr/bin/python3 -I /usr/local/lib/stillsuit/ssh-relay.py &
relay=$!
i=0
while [ ! -S "$sock" ]; do
    # A relay that already exited will not create the socket.
    if [ "$i" -ge 50 ] || ! kill -0 "$relay" 2>/dev/null; then
        if [ "$mode" = optional ]; then
            echo "stillsuit: warning: the SSH relay did not start, $sock is missing. ssh in this session has no agent." >&2
            break
        fi
        echo "stillsuit: the SSH relay did not start, $sock is missing" >&2
        exit 122
    fi
    sleep 0.1
    i=$((i + 1))
done
# Only the project dir is checked, not its parents. The list matches
# container.MiseConfigFiles. The generated global config also makes it run,
# the project dir needs no mise config then.
run_mise=
for f in mise.toml mise.local.toml .mise.toml .mise.local.toml mise/config.toml .mise/config.toml .config/mise.toml .config/mise/config.toml .config/mise/mise.toml .tool-versions; do
    if [ -f "$f" ]; then
        run_mise=1
        break
    fi
done
if [ -z "$run_mise" ] && [ -f /etc/stillsuit/mise/config.toml ]; then
    run_mise=1
fi
if [ -n "$run_mise" ]; then
    # The ceiling keeps mise from loading, and so trusting, a config
    # above the project dir. It is set for this command only. stdout
    # stays for claude.
    MISE_CEILING_PATHS=$(dirname "$(pwd -P)") mise install >&2
    rc=$?
    if [ "$rc" -gt 128 ]; then
        exit "$rc"
    fi
    if [ "$rc" -ne 0 ]; then
        echo "stillsuit: mise install failed with exit $rc" >&2
        exit 123
    fi
fi
exec "$@"
