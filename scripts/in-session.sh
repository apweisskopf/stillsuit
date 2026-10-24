#!/bin/sh
# Runs a command inside the running stillsuit session of the current
# project dir. Start stillsuit in the project dir first, then run this
# from a second terminal in the same dir.
#
# Usage: scripts/in-session.sh <command> [args...]
#
# The session container is found by its stillsuit.session label and its
# workdir, which is the project dir. Set STILLSUIT_CONTAINER to pick a
# container by name or id instead.
#
# Env vars starting with E2E_, REAL_GH_ or STILLSUIT_REAL_GITHUB are passed
# into the container.

set -eu

if [ "$#" -eq 0 ]; then
	echo "usage: $0 <command> [args...]" >&2
	exit 2
fi

dir=$(pwd -P)

if [ -n "${STILLSUIT_CONTAINER:-}" ]; then
	ctr=$STILLSUIT_CONTAINER
else
	ctr=""
	for id in $(podman ps --filter label=stillsuit.session --format '{{.ID}}'); do
		wd=$(podman inspect --format '{{.Config.WorkingDir}}' "$id")
		if [ "$wd" = "$dir" ]; then
			if [ -n "$ctr" ]; then
				echo "more than one stillsuit session runs in $dir, set STILLSUIT_CONTAINER" >&2
				exit 1
			fi
			ctr=$id
		fi
	done
	if [ -z "$ctr" ]; then
		echo "no running stillsuit session in $dir, start stillsuit here first" >&2
		exit 1
	fi
fi

set -- -w "$dir" "$ctr" "$@"
for name in $(env | sed -n 's/^\(E2E_[A-Za-z0-9_]*\)=.*/\1/p; s/^\(REAL_GH_[A-Za-z0-9_]*\)=.*/\1/p; s/^\(STILLSUIT_REAL_GITHUB\)=.*/\1/p'); do
	set -- -e "$name" "$@"
done

if [ -t 0 ] && [ -t 1 ]; then
	set -- -t "$@"
fi

exec podman exec -i "$@"
