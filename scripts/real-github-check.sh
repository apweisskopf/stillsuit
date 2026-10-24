#!/bin/sh
# Manual checks of the GitHub proxy against REAL GitHub. Run it INSIDE a
# session, for example with: mise run real-github-check
#
# This script contacts real GitHub. It never runs in CI or in go test.
#
# Run it from the project dir, for example:
#   STILLSUIT_REAL_GITHUB=1 mise run real-github-check
#
# Inputs:
#   STILLSUIT_REAL_GITHUB=1  required, confirms you want to contact real GitHub
#   REAL_GH_REPO             optional, owner/repo to read. Default: the
#                            GitHub repo of the origin remote
#   REAL_GH_PR               optional, a pull request number in that repo.
#                            Default: the newest PR in any state. The
#                            gh pr view case is skipped if there is none.
#
# The write cases target the real repo, but each one also fails at GitHub if
# the proxy ever lets it through: a dry-run push, a comment on an issue
# number that does not exist, and mutations with fake node ids. A write case
# passes only if the output has the proxy deny message. A GitHub 404 or 401
# means the proxy let it through.
#
# After the run, read the session log and check the allow and deny lines,
# see docs/testing.md.
#
# Prints one PASS, FAIL or SKIP line per case. Exits 1 on any FAIL.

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

if [ "${STILLSUIT_REAL_GITHUB:-}" != 1 ]; then
    echo "refusing to run, set STILLSUIT_REAL_GITHUB=1 to contact real GitHub" >&2
    exit 2
fi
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

echo "WARNING: this script contacts real GitHub through the proxy of this session."
echo "Repo: $repo"
echo

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# A read case passes if the command succeeds.
read_case() {
    name=$1
    shift
    if out=$("$@" 2>&1); then
        ok "$name"
    else
        bad "$name" "$out"
    fi
}

# A write case passes only if the output has the proxy deny message.
write_case() {
    name=$1
    shift
    out=$("$@" 2>&1)
    if printf '%s\n' "$out" | grep -q 'denied by GitHub proxy'; then
        ok "$name is denied"
    else
        bad "$name was not denied by the proxy" "$out"
    fi
}

# Read cases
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
    skp "gh pr view" "no pull request in $repo"
fi
read_case "gh repo view" gh repo view "$repo"
read_case "gh issue list" gh issue list -R "$repo"

# gh api graphql --input must send Content-Type: application/json. The proxy
# returns 403 otherwise. That is a FAIL of the rule, fix it in internal/ghproxy/rules.
owner=${repo%%/*}
name=${repo#*/}
printf '{"query":"query($o:String!,$n:String!){repository(owner:$o,name:$n){nameWithOwner}}","variables":{"o":"%s","n":"%s"}}\n' \
    "$owner" "$name" > "$tmp/query.json"
if out=$(gh api graphql --verbose --input "$tmp/query.json" 2>&1); then
    ok "gh api graphql --input"
else
    bad "gh api graphql --input" "$out"
fi
ct=$(printf '%s\n' "$out" | grep -i '^> *content-type:' | head -n 1)
echo "     Content-Type sent by gh: ${ct:-none seen}"

# Write cases. They target the real repo, but each one also fails at GitHub.
git init -q "$tmp/push"
git -C "$tmp/push" -c user.name=check -c user.email=check@example.invalid \
    commit -q --allow-empty -m check
write_case "git push" git -C "$tmp/push" push --dry-run "https://github.com/$repo.git" HEAD:refs/heads/stillsuit-check-never-created

# GraphQL mutations with fake node ids. The gh pr and gh issue commands read
# the repo first, so only a direct mutation tests the write rule.
mutate() { gh api graphql -f query="$1"; }
write_case "graphql addComment" mutate 'mutation{addComment(input:{subjectId:"X",body:"check"}){clientMutationId}}'
write_case "graphql mergePullRequest" mutate 'mutation{mergePullRequest(input:{pullRequestId:"X"}){clientMutationId}}'
write_case "graphql closePullRequest" mutate 'mutation{closePullRequest(input:{pullRequestId:"X"}){clientMutationId}}'
write_case "graphql createIssue" mutate 'mutation{createIssue(input:{repositoryId:"X",title:"check"}){clientMutationId}}'

write_case "gh api POST" gh api -X POST "repos/$repo/issues/999999999/comments" -f body=check

# Bypass case: without the proxy env, GitHub is read-only and unauthenticated
code=$(env -u HTTP_PROXY -u HTTPS_PROXY -u ALL_PROXY -u http_proxy -u https_proxy -u all_proxy \
    curl -s -o /dev/null -w '%{http_code}' https://api.github.com/user 2>&1)
if [ "$code" = 401 ]; then
    ok "curl api.github.com/user without proxy gets 401"
else
    bad "curl api.github.com/user without proxy did not get 401" "got: $code"
fi

echo
echo "pass=$pass fail=$fail skip=$skip"
echo "Now read the session log, see docs/testing.md."
[ "$fail" -eq 0 ]
