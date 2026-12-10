#!/usr/bin/env bash
# review-upstream.sh - summarize what an upstream release changed in the
# areas that matter for security and for our patches.
#
#   alti/review-upstream.sh v0.3.6 v0.3.7
#
# Read-only: prints a report, changes nothing. Step 2 of the intake
# procedure in alti/MAINTAINING.md.
set -uo pipefail

OLD="${1:?usage: review-upstream.sh <old-tag> <new-tag>}"
NEW="${2:?usage: review-upstream.sh <old-tag> <new-tag>}"
REPO="$(git -C "$(dirname "$(readlink -f "$0")")" rev-parse --show-toplevel)"
cd "$REPO"
git fetch -q upstream --tags || { echo "fetch failed"; exit 1; }

h() { printf '\n\033[1m== %s\033[0m\n' "$*"; }

# Security-sensitive paths: any change here gets read line by line.
SENSITIVE=(
    internal/email/sanitizer.go
    frontend/src/lib/components/viewer/EmailBody.svelte
    app/app.go
    app/attachment.go
    internal/certificate
    internal/oauth2
    internal/credentials
    internal/crypto
    internal/keyring
    internal/ipc
    internal/platform
    internal/imap/client.go
    internal/imap/xoauth2.go
    build/flatpak
    main.go
)
# Files our patches touch: expect rebase conflicts here.
# Measured from the upstream tag our stack currently sits on, not from OLD.
BASE=$(git describe --tags --abbrev=0 --exclude '*-alti*' alti 2>/dev/null)
PATCHED=$(git diff --name-only "$BASE" alti -- . ':!alti' 2>/dev/null | sort -u)

h "Commits $OLD..$NEW"
git log --oneline --no-merges "$OLD..$NEW" | head -80
echo "($(git rev-list --count --no-merges "$OLD..$NEW") commits)"

h "Security-sensitive paths changed (read these diffs)"
git diff --stat "$OLD" "$NEW" -- "${SENSITIVE[@]}" || true

h "Sandbox permissions (finish-args) changes"
git diff "$OLD" "$NEW" -- build/flatpak/flathub/io.github.hkdb.Aerion.yml | grep -E '^[+-]\s*- --' || echo "none"

h "New outbound URLs in Go code"
git diff "$OLD" "$NEW" -- '*.go' ':!*_test.go' | grep -E '^\+' | grep -oE 'https?://[A-Za-z0-9./_-]+' | sort -u || true

h "Dependency changes"
git diff "$OLD" "$NEW" -- go.mod | grep -E '^[+-]\s' || echo "go.mod: none"
git diff --stat "$OLD" "$NEW" -- frontend/package.json frontend/package-lock.json || true

h "Migrations added (ours live in forkschema.go and must not collide)"
git diff "$OLD" "$NEW" -- internal/database/migrations.go | grep -E '^\+\s*Version:' || echo "none"

h "Files our patches touch that upstream also changed (rebase conflict risk)"
for f in $PATCHED; do
    git diff --quiet "$OLD" "$NEW" -- "$f" 2>/dev/null || echo "  $f"
done

h "Upstream changelog entry"
git show "$NEW:CHANGELOG.md" 2>/dev/null | sed -n '1,60p'

if command -v govulncheck >/dev/null; then
    h "govulncheck ($NEW)"
    tmp="$(mktemp -d)"; git worktree add -q "$tmp" "$NEW" && (cd "$tmp" && govulncheck ./... ); git worktree remove --force "$tmp"
else
    h "govulncheck not installed: go install golang.org/x/vuln/cmd/govulncheck@latest"
fi
