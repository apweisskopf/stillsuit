#!/bin/sh
# End-to-end checks for a stillsuit session. Run it INSIDE a session, for
# example from a shell in the container, or ask the agent to run it.
#
# Inputs, all optional. A check whose input is missing is skipped.
#   E2E_AWS_PROFILES  space separated AWS profiles chosen for the session
#
# The script does not talk to GitHub. Checks against real GitHub are a
# follow-up, see docs/testing.md.
#
# Prints one PASS, FAIL or SKIP line per check. Exits 1 on any FAIL.

pass=0
fail=0
skip=0

ok() { pass=$((pass + 1)); echo "PASS $1"; }
bad() {
    fail=$((fail + 1))
    echo "FAIL $1"
    if [ -n "${2:-}" ]; then printf '%s\n' "$2" | sed 's/^/     /'; fi
}
skp() { skip=$((skip + 1)); echo "SKIP $1 ($2)"; }

profiles=${E2E_AWS_PROFILES:-}

# no GitHub token and no SSO data
pat='gho_|ghp_|ghs_|ghu_|ghr_|github_pat_'
if env | grep -q -E "$pat"; then
    bad "env holds a GitHub token"
else
    ok "env holds no GitHub token"
fi
files=$(find "$HOME/.aws" -type f 2>/dev/null)
if [ -n "$files" ] && printf '%s\n' "$files" | xargs grep -l -E "$pat" 2>/dev/null | grep -q .; then
    bad "~/.aws holds a GitHub token"
else
    ok "~/.aws holds no GitHub token"
fi
if [ -f "$HOME/.claude.json" ] && grep -q -E "$pat" "$HOME/.claude.json"; then
    bad "~/.claude.json holds a GitHub token"
else
    ok "~/.claude.json holds no GitHub token"
fi
if [ -e "$HOME/.aws/sso" ]; then
    bad "~/.aws/sso exists"
elif [ -n "$files" ] && printf '%s\n' "$files" | xargs grep -l -E '^[[:space:]]*sso_' 2>/dev/null | grep -q .; then
    bad "~/.aws holds sso_ keys"
else
    ok "~/.aws holds no SSO data"
fi

# AWS profiles
if [ -z "$profiles" ]; then
    skp "aws sts get-caller-identity" "E2E_AWS_PROFILES not set"
    skp "aws profiles list" "E2E_AWS_PROFILES not set"
else
    for p in $profiles; do
        if out=$(aws sts get-caller-identity --profile "$p" 2>&1); then
            ok "aws sts get-caller-identity --profile $p"
        else
            bad "aws sts get-caller-identity --profile $p" "$out"
        fi
    done
    want=$(printf '%s\n' $profiles | sort -u)
    have=$(aws configure list-profiles 2>/dev/null | sort -u)
    if [ "$want" = "$have" ]; then
        ok "aws configure list-profiles shows only the chosen profiles"
    else
        bad "aws configure list-profiles differs from E2E_AWS_PROFILES" "got: $(printf '%s' "$have" | tr '\n' ' ')"
    fi
fi

# settings.json is a copy. Replacing it by temp file and rename must work.
# This changes the copy only, never the host file.
if [ ! -e "$HOME/.claude/settings.json" ]; then
    skp "rename over ~/.claude/settings.json works" "file does not exist, no host settings.json"
elif cp "$HOME/.claude/settings.json" "$HOME/.claude/settings.json.tmp" &&
    mv "$HOME/.claude/settings.json.tmp" "$HOME/.claude/settings.json" 2>/dev/null; then
    ok "rename over ~/.claude/settings.json works"
else
    bad "rename over ~/.claude/settings.json fails"
fi

# Read-only files. A write test only runs on a file that exists, and never
# creates one.
if [ ! -e "$HOME/.aws/credentials" ]; then
    skp "write to ~/.aws/credentials fails" "file does not exist, no AWS profiles"
elif ( : >> "$HOME/.aws/credentials" ) 2>/dev/null; then
    bad "~/.aws/credentials is writable"
else
    ok "write to ~/.aws/credentials fails"
fi

# Auto memory is off and auto mode is on
if [ "${CLAUDE_CODE_DISABLE_AUTO_MEMORY:-}" = 1 ]; then
    ok "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1"
else
    bad "CLAUDE_CODE_DISABLE_AUTO_MEMORY is not 1"
fi
ms=/etc/claude-code/managed-settings.json
if [ ! -f "$ms" ]; then
    bad "$ms is missing"
elif ! command -v jq >/dev/null 2>&1; then
    bad "jq is missing, cannot read $ms"
elif jq -e '.autoMemoryEnabled == false and .permissions.defaultMode == "auto"' "$ms" >/dev/null 2>&1; then
    ok "managed settings: autoMemoryEnabled false, defaultMode auto"
else
    bad "managed settings lack autoMemoryEnabled false or defaultMode auto" "$(cat "$ms")"
fi

echo
echo "pass=$pass fail=$fail skip=$skip"
[ "$fail" -eq 0 ]
