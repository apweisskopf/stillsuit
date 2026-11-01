// Package gitlab gives the container git access to one self-hosted
// GitLab with a short-lived session token.
//
// On the host it reads the developer's token from glab, turns the
// gitlab config rules into project ids, mints a fine-grained personal
// access token for the session, revokes it at exit and revokes the
// leftovers of dead sessions. GitLab enforces the project scope of the
// token, so there is no GitLab proxy.
//
// For the container it writes the token to the session gitlab/ dir and
// returns the read-only mount of that dir and the git config that hands
// the token to git for the GitLab host only.
package gitlab
