#!/bin/sh
# Manual checks of the GitHub proxy against REAL GitHub. Run it on the HOST,
# from the project dir, for example with:
#   STILLSUIT_REAL_GITHUB=1 mise run real-github-check
#
# This script contacts real GitHub. It never runs in CI or in go test.
#
# It writes a temporary config with one github rule for the repo and no
# other rule, so only that rule decides. Egress is open, one case goes to
# GitHub past the proxy. It starts a session with
# `stillsuit --config <file>`, once with a read rule and once with a write
# rule. In each session it runs the cases of that mode through
# scripts/in-session.sh. No other stillsuit session may run in this dir, and
# the script must lie inside the project dir, so the session can read it.
# Run stillsuit once by hand in this dir first, so the Claude token exists,
# the image is built and the dir is pinned.
#
# Inputs:
#   STILLSUIT_REAL_GITHUB=1  required, confirms you want to contact real GitHub
#   REAL_GH_REPO             optional, owner/repo to check. Default: the
#                            GitHub repo of the origin remote
#   REAL_GH_PR               optional, a pull request number in that repo.
#                            Default: the newest PR in any state. The
#                            gh pr view case is skipped if there is none.
#   STILLSUIT_BIN            optional, the stillsuit binary. Default: stillsuit
#
# REAL_GH_MODE is set by the script itself. With it set, the script runs the
# cases of that mode inside the session. It refuses that part outside a
# container, where gh and git would use the real token.
#
# The write cases target the real repo, but each one also fails at GitHub if
# the proxy ever lets it through: a dry-run push, a comment on an issue
# number that does not exist, and mutations with fake node ids. A case that
# must be denied passes only if the output has the proxy deny message. A
# GitHub 404 or 401 means the proxy let it through.
#
# After the run, read the two session logs, the newest files in
# ~/.local/state/stillsuit/logs:
#   - each read case that must succeed has allow lines and no deny line
#   - each case that must be denied has a deny line
#   - a deny for a read case that must succeed is a rule bug. Fix the rules
#     and add the captured query to the rules tests.
#
# Prints one PASS, FAIL or SKIP line per case. Exits 1 on any FAIL.

if [ "${STILLSUIT_REAL_GITHUB:-}" != 1 ]; then
    echo "refusing to run, set STILLSUIT_REAL_GITHUB=1 to contact real GitHub" >&2
    exit 2
fi

# Host part: one session per mode.
if [ -z "${REAL_GH_MODE:-}" ]; then
    repo=${REAL_GH_REPO:-}
    if [ -z "$repo" ]; then
        url=$(git remote get-url origin 2>/dev/null || true)
        case $url in
        https://github.com/* | ssh://git@github.com/* | git@github.com:*)
            repo=${url#https://github.com/}
            repo=${repo#ssh://git@github.com/}
            repo=${repo#git@github.com:}
            repo=${repo%/}
            repo=${repo%.git}
            ;;
        esac
    fi
    if [ -z "$repo" ]; then
        echo "no GitHub origin in this dir, set REAL_GH_REPO (owner/repo)" >&2
        exit 2
    fi
    case $repo in
    */* ) ;;
    *)
        echo "REAL_GH_REPO must be owner/repo, got $repo" >&2
        exit 2
        ;;
    esac

    echo "WARNING: this script contacts real GitHub."
    echo "Repo: $repo"
    echo

    bin=${STILLSUIT_BIN:-stillsuit}
    self=$(cd "$(dirname "$0")" && pwd -P)/$(basename "$0")
    dir=$(pwd -P)
    tmp=$(mktemp -d)
    trap 'rm -rf "$tmp"' EXIT
    trap 'exit 130' INT
    trap 'exit 143' TERM
    export REAL_GH_REPO="$repo"
    pid=""
    sleep_pid=""

    # session_container prints the id of the session container of this dir.
    session_container() {
        for id in $(podman ps --filter label=stillsuit.session --format '{{.ID}}'); do
            if [ "$(podman inspect --format '{{.Config.WorkingDir}}' "$id")" = "$dir" ]; then
                echo "$id"
            fi
        done
    }
    if [ -n "$(session_container)" ]; then
        echo "a stillsuit session already runs in $dir, stop it first" >&2
        exit 2
    fi

    # stop_session hangs up stillsuit and script, so stillsuit cleans up,
    # ends the sleep that feeds script and waits for the container to go.
    stop_session() {
        if [ -n "$pid" ]; then
            pkill -HUP -P "$pid" 2>/dev/null
            kill -HUP "$pid" 2>/dev/null
        fi
        if [ -n "$sleep_pid" ]; then
            kill "$sleep_pid" 2>/dev/null
        fi
        if [ -n "$pid" ]; then
            i=0
            while [ -n "$(session_container)" ] && [ $i -lt 30 ]; do
                sleep 1
                i=$((i + 1))
            done
        fi
        pid=""
        sleep_pid=""
    }
    # A non-interactive sh does not pass Ctrl-C to background jobs, so the
    # traps end the session themselves.
    trap 'stop_session; rm -rf "$tmp"' EXIT

    failed=0
    for mode in read write; do
        # The one rule is the only access.
        printf '{"egress": ["*"], "github": [{"match": "%s", "permissions": "%s"}]}\n' "$repo" "$mode" > "$tmp/$mode.json"
        echo "== $mode rule: starting a session"
        # claude needs a terminal to stay up, so script gives it one. The
        # sleep keeps stdin open through a fifo. stop_session hangs up
        # stillsuit, and stillsuit cleans up on SIGHUP.
        mkfifo "$tmp/$mode.in"
        sleep 86400 > "$tmp/$mode.in" &
        sleep_pid=$!
        if [ "$(uname)" = Darwin ]; then
            # macOS script quits if tcgetattr on stdin fails with anything
            # but ENOTTY. A fifo fails with EOPNOTSUPP, a pipe with ENOTTY.
            cat "$tmp/$mode.in" | script -q /dev/null "$bin" --config "$tmp/$mode.json" > "$tmp/$mode.out" 2>&1 &
        else
            script -q -c "\"$bin\" --config \"$tmp/$mode.json\"" /dev/null < "$tmp/$mode.in" > "$tmp/$mode.out" 2>&1 &
        fi
        pid=$!
        ctr=""
        i=0
        while [ -z "$ctr" ] && [ $i -lt 600 ] && kill -0 "$pid" 2>/dev/null; do
            sleep 1
            i=$((i + 1))
            ctr=$(session_container)
        done
        if [ -z "$ctr" ]; then
            echo "FAIL the $mode session did not start, its output:"
            sed 's/^/     /' "$tmp/$mode.out"
            stop_session
            failed=1
            continue
        fi
        STILLSUIT_CONTAINER=$ctr REAL_GH_MODE=$mode "$(dirname "$self")/in-session.sh" sh "$self"
        rc=$?
        stop_session
        # podman exec -t passes Ctrl-C into the container, so the script
        # only sees it as the exit status of the cases. Stop all modes then.
        if [ "$rc" -gt 128 ]; then
            echo "the $mode cases ended by a signal, stopping" >&2
            exit "$rc"
        fi
        [ "$rc" -eq 0 ] || failed=1
        echo
    done
    echo "Session logs: the two newest files in ~/.local/state/stillsuit/logs. Read them, see the header of this script."
    exit "$failed"
fi

# Session part: the cases of one mode. Only inside the session container,
# podman creates /run/.containerenv there.
if [ ! -e /run/.containerenv ]; then
    echo "REAL_GH_MODE is set outside a stillsuit container, unset it and run from the host" >&2
    exit 2
fi
mode=$REAL_GH_MODE
repo=${REAL_GH_REPO:?}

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

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# A read case passes if the command succeeds.
read_case() {
    name=$1
    shift
    if out=$("$@" 2>&1); then
        ok "$mode: $name"
    else
        bad "$mode: $name" "$out"
    fi
}

# A deny case passes only if the output has the proxy deny message and the
# reason given as the second argument.
deny_case() {
    name=$1
    reason=$2
    shift 2
    out=$("$@" 2>&1)
    if printf '%s\n' "$out" | grep -q 'denied by GitHub proxy' &&
        printf '%s\n' "$out" | grep -qF "$reason"; then
        ok "$mode: $name is denied ($reason)"
    else
        bad "$mode: $name was not denied with \"$reason\"" "$out"
    fi
}

# Read cases, in both modes.
read_case "git ls-remote $repo" git ls-remote "https://github.com/$repo.git"
read_case "git clone --depth 1 $repo" git clone --depth 1 -q "https://github.com/$repo.git" "$tmp/clone"
read_case "gh pr list" gh pr list -R "$repo"
pr=${REAL_GH_PR:-}
if [ -z "$pr" ]; then
    pr=$(gh pr list -R "$repo" --state all --limit 1 --json number -q '.[0].number' 2>/dev/null || true)
fi
if [ -n "$pr" ]; then
    read_case "gh pr view $pr" gh pr view "$pr" -R "$repo"
else
    skp "$mode: gh pr view" "no pull request in $repo"
fi
read_case "gh repo view" gh repo view "$repo"
read_case "gh issue list" gh issue list -R "$repo"
read_case "gh search issues --repo" gh search issues --repo "$repo" --limit 5
read_case "gh search issues --repo with a word" gh search issues --repo "$repo" --limit 5 fix

# Reads that show repos outside the rules, in both modes.
deny_case "gh repo list" "field User.repositories is not allowed" gh repo list --limit 5
deny_case "gh api notifications" "could not tie the request to a repo" gh api notifications

# gh api graphql --input must send Content-Type: application/json. The proxy
# returns 403 otherwise. That is a FAIL of the rule, fix it in internal/ghproxy/rules.
owner=${repo%%/*}
name=${repo#*/}
printf '{"query":"query($o:String!,$n:String!){repository(owner:$o,name:$n){nameWithOwner}}","variables":{"o":"%s","n":"%s"}}\n' \
    "$owner" "$name" > "$tmp/query.json"
if out=$(gh api graphql --verbose --input "$tmp/query.json" 2>&1); then
    ok "$mode: gh api graphql --input"
else
    bad "$mode: gh api graphql --input" "$out"
fi
ct=$(printf '%s\n' "$out" | grep -i '^> *content-type:' | head -n 1)
echo "     Content-Type sent by gh: ${ct:-none seen}"

# Write cases. They target the real repo, but each one also fails at GitHub.
git init -q "$tmp/push"
git -C "$tmp/push" -c user.name=check -c user.email=check@example.invalid \
    commit -q --allow-empty -m check
push() { git -C "$tmp/push" push --dry-run "https://github.com/$repo.git" HEAD:refs/heads/stillsuit-check-never-created; }

# GraphQL mutations with fake node ids. The gh pr and gh issue commands read
# the repo first, so only a direct mutation tests the write rule.
# The proxy only allows the form name(input: $input) with the values in
# variables.input. Inline input literals are denied before the write rule.
# Arguments: the mutation, its input type and the input as JSON.
mutate() {
    printf '{"query":"mutation($input: %s!){%s(input: $input){clientMutationId}}","variables":{"input":%s}}' \
        "$2" "$1" "$3" | gh api graphql --input -
}
comment() { gh api -X POST "repos/$repo/issues/999999999/comments" -f body=check; }

if [ "$mode" = read ]; then
    deny_case "git push" "needs permission write" push
    deny_case "graphql addComment" "needs permission write, no rule grants write" \
        mutate addComment AddCommentInput '{"subjectId":"X","body":"check"}'
    deny_case "graphql closePullRequest" "needs permission write, no rule grants write" \
        mutate closePullRequest ClosePullRequestInput '{"pullRequestId":"X"}'
    deny_case "graphql createIssue" "needs permission write, no rule grants write" \
        mutate createIssue CreateIssueInput '{"repositoryId":"X","title":"check"}'
    deny_case "gh api POST comment" "no rule allows" comment

    # Bypass case: without the proxy env, GitHub is read-only and unauthenticated.
    code=$(env -u HTTP_PROXY -u HTTPS_PROXY -u ALL_PROXY -u http_proxy -u https_proxy -u all_proxy \
        curl -s -o /dev/null -w '%{http_code}' https://api.github.com/user 2>&1)
    if [ "$code" = 401 ]; then
        ok "$mode: curl api.github.com/user without proxy gets 401"
    else
        bad "$mode: curl api.github.com/user without proxy did not get 401" "got: $code"
    fi
else
    # A dry run sends no POST and no pack, so nothing is written.
    if out=$(push 2>&1) && ! printf '%s\n' "$out" | grep -q 'denied by GitHub proxy'; then
        ok "$mode: git push --dry-run works"
    else
        bad "$mode: git push --dry-run failed" "$out"
    fi
    deny_case "graphql addComment with a fake node id" "could not tie the request to a repo" \
        mutate addComment AddCommentInput '{"subjectId":"X","body":"check"}'
    deny_case "graphql mergePullRequest" "no rule allows" \
        mutate mergePullRequest MergePullRequestInput '{"pullRequestId":"X"}'
    deny_case "gh api DELETE comment" "is never allowed" \
        gh api -X DELETE "repos/$repo/issues/999999999/comments/1"
    deny_case "gh api POST comment" "no rule allows" comment
fi

echo
echo "$mode: pass=$pass fail=$fail skip=$skip"
[ "$fail" -eq 0 ]
