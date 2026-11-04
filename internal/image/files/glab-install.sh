#!/bin/sh
# Installs the newest glab release from its .deb and checks the sha256 of
# the download against checksums.txt of the release. glab has no apt repo.
# The release has no signature, so the check only guards against a broken
# download. Any failed call fails the install.
set -eu

project=https://gitlab.com/api/v4/projects/gitlab-org%2Fcli
release_url=https://gitlab.com/gitlab-org/cli/-/releases

arch=$(dpkg --print-architecture)
case "$arch" in
    amd64 | arm64) ;;
    *) echo "glab-install: unsupported architecture $arch" >&2; exit 1 ;;
esac

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# The permalink answers with the newest release as JSON. Its tag_name is
# v<version>, for example v1.128.0. The version is the tag without the v.
curl -fsSL "$project/releases/permalink/latest" -o "$tmp/release.json"
tag=$(grep -o '"tag_name" *: *"[^"]*"' "$tmp/release.json" | head -n 1 | sed 's/.*: *"\(.*\)"/\1/')
version=${tag#v}
case "$version" in
    '' | *[!0-9.]* | .* | *. | *..*) echo "glab-install: no release version found, got '$tag'" >&2; exit 1 ;;
esac

deb="glab_${version}_linux_${arch}.deb"
base="$release_url/v${version}/downloads"
curl -fsSL "$base/$deb" -o "$tmp/$deb"
curl -fsSL "$base/checksums.txt" -o "$tmp/checksums.txt"

want=$(awk -v f="$deb" '{ n = $2; sub(/^\*/, "", n) } n == f { print $1; exit }' "$tmp/checksums.txt")
if [ -z "$want" ]; then
    echo "glab-install: no checksum for $deb in checksums.txt" >&2
    exit 1
fi
got=$(sha256sum "$tmp/$deb" | awk '{ print $1 }')
if [ "$got" != "$want" ]; then
    echo "glab-install: checksum mismatch for $deb" >&2
    exit 1
fi

DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends "$tmp/$deb"
