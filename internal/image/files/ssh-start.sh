#!/bin/sh
# Starts the SSH relay, waits up to 5 seconds for its socket and then runs
# the args after the first in its place. stillsuit passes claude and the
# claude args. The first arg says what happens if the socket does not show
# up: required exits 122, optional prints a warning and runs the args.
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
exec "$@"
