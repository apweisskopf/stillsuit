#!/bin/sh
# Resets the integration test state, so the next run builds the test images
# from scratch, the refresh layer too. It removes:
#
# - the stillsuit-test images, with their cached layers
# - the test CAs, see testDir in internal/image
# - the Go test cache. It is global for the user, so it is cleared for
#   all Go projects.
#
# The stillsuit images of a real run and all other images stay.

set -eu

# The test CA dir, the same path as testDir in internal/image. The
# default is in the user cache dir, with the rules of os.UserCacheDir in
# Go.
dir=${STILLSUIT_TEST_CA_DIR:-}
case "$dir" in
"" | /*) ;;
*)
	echo "STILLSUIT_TEST_CA_DIR \"$dir\" must be an absolute path" >&2
	exit 1
	;;
esac
if [ -z "$dir" ]; then
	cache=
	if [ "$(uname)" != Darwin ]; then
		cache=${XDG_CACHE_HOME:-}
		case "$cache" in
		"" | /*) ;;
		*)
			echo "XDG_CACHE_HOME \"$cache\" must be an absolute path" >&2
			exit 1
			;;
		esac
	fi
	if [ -z "$cache" ]; then
		if [ -z "${HOME:-}" ]; then
			echo "neither XDG_CACHE_HOME nor HOME is set" >&2
			exit 1
		fi
		case "$(uname)" in
		Darwin) cache="$HOME/Library/Caches" ;;
		*) cache="$HOME/.cache" ;;
		esac
	fi
	dir="$cache/stillsuit-test/ca"
fi

if command -v podman >/dev/null 2>&1; then
	# A failed listing fails the script. podman shows a local image as
	# localhost/<name>.
	all=$(podman images --format '{{.Repository}}:{{.Tag}}')
	images=$(printf '%s\n' "$all" | sed -n 's#^localhost/\(stillsuit-test:[^<].*\)$#\1#p')
	if [ -n "$images" ]; then
		# No --force, so an image that a container uses stays and the
		# script fails.
		# shellcheck disable=SC2086
		podman rmi $images
	fi
else
	echo "podman not found, no images removed" >&2
fi

# Only the CA dirs the tests create. Other files in the dir stay.
rm -rf "$dir/stillsuit" "$dir/proxy"
rmdir "$dir" 2>/dev/null || true

go clean -testcache
