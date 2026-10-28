#!/bin/sh
# Starts the SSH relay, waits up to 5 seconds for its socket and then runs
# the args in its place. stillsuit passes claude and the claude args.
# Exits 122 if the socket does not show up.
sock=/tmp/stillsuit-ssh/agent.sock
/usr/bin/python3 -I /usr/local/lib/stillsuit/ssh-relay.py &
relay=$!
i=0
while [ ! -S "$sock" ]; do
    # A relay that already exited will not create the socket.
    if [ "$i" -ge 50 ] || ! kill -0 "$relay" 2>/dev/null; then
        echo "stillsuit: the SSH relay did not start, $sock is missing" >&2
        exit 122
    fi
    sleep 0.1
    i=$((i + 1))
done
exec "$@"
