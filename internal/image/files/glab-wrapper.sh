#!/bin/sh
# Runs the real glab with the stillsuit session token for the GitLab host.
# The token is only in the env of glab, never in the env of the agent.
token_file=/etc/stillsuit/gitlab/token
if [ -z "${STILLSUIT_GITLAB_HOST:-}" ]; then
    echo "glab: STILLSUIT_GITLAB_HOST is not set. GitLab is not configured for this session." >&2
    exit 1
fi
# A missing or empty file means no token.
if [ ! -s "$token_file" ]; then
    echo "glab: this session has no GitLab token. Run stillsuit add gitlab on the host." >&2
    exit 1
fi
# Outer values must not win over the session token.
unset GITLAB_TOKEN GITLAB_ACCESS_TOKEN OAUTH_TOKEN
# Read on each call, so a refreshed token file is picked up.
GITLAB_TOKEN=$(cat "$token_file") || exit 1
export GITLAB_TOKEN
export GITLAB_HOST="$STILLSUIT_GITLAB_HOST"
# Outer values must not win over the configured host and context root.
unset GITLAB_URI GL_HOST GITLAB_API_HOST GITLAB_SUBFOLDER
if [ -n "${STILLSUIT_GITLAB_ROOT:-}" ]; then
    export GITLAB_SUBFOLDER="$STILLSUIT_GITLAB_ROOT"
fi
export GLAB_API_PROTOCOL=https
export GLAB_GIT_PROTOCOL=https
# The agent has no terminal to answer prompts.
export GLAB_NO_PROMPT=1
# The update check calls gitlab.com. Telemetry posts to the GitLab host.
export GLAB_CHECK_UPDATE=false
export GLAB_SEND_TELEMETRY=false
exec /usr/bin/glab "$@"
