"""Relay from the ssh-agent socket in the container to the stillsuit SSH
agent filter on the host.

The filter listens on TCP. ssh needs a unix socket. For each client
connection the relay opens one TCP connection to the filter, sends the
password line and then copies bytes both ways. It does not contact the
filter at start. A failed dial closes that client connection, so ssh goes
on without an agent.

Started by stillsuit-ssh-start with /usr/bin/python3 -I.
"""

import os
import socket
import sys
import threading
import time

SOCK_DIR = "/tmp/stillsuit-ssh"
SOCK = SOCK_DIR + "/agent.sock"
DIAL_TIMEOUT = 10


def main():
    addr = os.environ.get("STILLSUIT_SSH_AGENT", "")
    password = os.environ.get("STILLSUIT_SSH_AGENT_PASSWORD", "")
    host, _, port = addr.rpartition(":")
    if not host or not port.isdigit() or not password:
        print("stillsuit-ssh-relay: STILLSUIT_SSH_AGENT or STILLSUIT_SSH_AGENT_PASSWORD is not set",
              file=sys.stderr)
        sys.exit(1)
    line = (password + "\n").encode()

    # mkdir fails if the dir exists, so nobody else can own it.
    os.mkdir(SOCK_DIR, 0o700)
    os.chmod(SOCK_DIR, 0o700)
    # The socket gets its final name only after listen, so a client that
    # sees agent.sock is never refused.
    tmp = SOCK + ".tmp"
    srv = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    old = os.umask(0o177)
    try:
        srv.bind(tmp)
    finally:
        os.umask(old)
    os.chmod(tmp, 0o600)
    srv.listen(16)
    os.rename(tmp, SOCK)

    while True:
        try:
            client, _ = srv.accept()
        except OSError:
            # A lasting error, such as no free fds, must not spin.
            time.sleep(0.1)
            continue
        threading.Thread(target=serve, args=(client, host, int(port), line), daemon=True).start()


def serve(client, host, port, line):
    try:
        upstream = socket.create_connection((host, port), timeout=DIAL_TIMEOUT)
        upstream.settimeout(None)
        upstream.sendall(line)
    except OSError:
        client.close()
        return
    back = threading.Thread(target=copy, args=(upstream, client), daemon=True)
    back.start()
    copy(client, upstream)
    back.join()
    client.close()
    upstream.close()


def copy(src, dst):
    """Copies src to dst until src ends. Then it shuts down both, so the
    copy in the other direction ends too. The agent protocol has no use
    for a half-closed connection."""
    try:
        while True:
            b = src.recv(65536)
            if not b:
                break
            dst.sendall(b)
    except OSError:
        pass
    for s in (src, dst):
        try:
            s.shutdown(socket.SHUT_RDWR)
        except OSError:
            pass


if __name__ == "__main__":
    main()
