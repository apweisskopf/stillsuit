#!/bin/sh
# Runs the real gh through the stillsuit GitHub proxy. The proxy holds the
# real token. gh gets a dummy one.
if [ -z "${STILLSUIT_GITHUB_PROXY:-}" ]; then
    echo "gh: STILLSUIT_GITHUB_PROXY is not set. Refusing to talk to GitHub directly." >&2
    exit 1
fi
unset GITHUB_TOKEN GITHUB_ENTERPRISE_TOKEN GH_ENTERPRISE_TOKEN
# NO_PROXY from the host could list github.com and skip the proxy. All gh
# traffic must go through it.
unset NO_PROXY no_proxy
export HTTPS_PROXY="$STILLSUIT_GITHUB_PROXY"
export https_proxy="$STILLSUIT_GITHUB_PROXY"
export GH_TOKEN=stillsuit-dummy-token
exec /usr/bin/gh "$@"
