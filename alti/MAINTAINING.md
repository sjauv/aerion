# Maintaining the fork (sjauv/aerion)

This fork carries a small, documented set of patches on top of upstream
[hkdb/aerion](https://github.com/hkdb/aerion) releases. Upstream does not take
general pull requests, so this is where our changes live. Deployment (vault,
sandbox, launcher) is in the separate `secure-aerion` repo.

The goal is to stay **upstream plus a thin patch stack**. Every patch costs
something on every upstream release, so a change has to earn its place.

## Principles

1. **Minimal divergence.** Prefer new files over edits to upstream files.
   When an upstream file must change, keep the edit small and comment it.
2. **Every patch is in the ledger.** [PATCHES.md](PATCHES.md) records why it
   exists, what it touches, and when we drop it.
3. **One logical change per commit.** The patch stack is the commit list
   `vX.Y.Z..alti`. Each commit must build and pass tests on its own, so any
   one can be dropped.
4. **Tests ship with the patch.** No patch without tests for its behaviour.
5. **Schema changes never use numbered migrations.** Use
   `internal/database/forkschema.go`: additive, nullable, idempotent. A
   numbered fork migration collides with upstream's next one, and a higher
   schema version makes the official build refuse the database.
6. **Upstream releases only.** Base on upstream release tags, never on
   `*-dev` branches.
7. **Security review before every intake** (checklist below). We run this
   on business mail.

## Branches, remotes, tags

| Name | What |
|---|---|
| `upstream` remote | `hkdb/aerion`, fetch only (push URL is `DISABLED`) |
| `origin` remote | `sjauv/aerion` (this fork) |
| `main` | Untouched mirror of upstream `main`. Never commit here. |
| `alti` | Default branch: latest upstream release tag + our patch stack. Rebased on every intake, pushed with `--force-with-lease`. |
| `feat/<name>` | Work in progress for one patch |
| `vX.Y.Z-alti.N` | Fork release tags. `N` restarts at 1 for each upstream release. Only tagged commits are built. |

Fresh clone:

```bash
git clone https://github.com/sjauv/aerion.git ~/code/aerion && cd ~/code/aerion
git remote add upstream https://github.com/hkdb/aerion.git
git remote set-url --push upstream DISABLED
git fetch upstream --tags
```

## Cadence

- **Check for upstream releases weekly:** `gh release list -R hkdb/aerion -L 3`.
- **Security fixes in upstream:** take them within days.
- **Otherwise:** skip releases that don't matter to us. Intake at least
  monthly so the rebase never gets large.

## Procedure: taking an upstream release

```bash
git fetch upstream --tags
alti/review-upstream.sh v<old> v<new>            # 1. read the report
git switch alti && git branch alti-before-v<new> # 2. safety branch
git rebase --onto v<new> v<old> alti             # 3. replay our patches
go test ./internal/... ./app/...                 # 4. tests (see note below)
git tag v<new>-alti.1 && alti/build-flatpak.sh   # 5. tag and build
sudo flatpak install --system --reinstall alti/dist/aerion-<new>-alti.1.flatpak
~/code/secure-aerion/verify.sh                   # 6. with Aerion closed
# 7. smoke test (below), then publish:
git push --force-with-lease origin alti && git push origin v<new>-alti.1
git push origin upstream/main:main               # keep the mirror current
```

1. **Review** with `review-upstream.sh` and the security checklist. Read every
   diff under the sensitive paths, not only the stat. Stop if anything
   weakens the sandbox, the sanitizer, TLS verification or credential
   handling, and decide explicitly.
2. **Migrations:** if upstream added numbered migrations, our
   `forkschema.go` entries are unaffected. If upstream adds a column with the
   same name as one of ours, drop our entry and the patch that needs it, and
   reconcile.
3. **Conflicts:** resolve in favour of upstream's structure, then re-apply
   our intent. If a patch now conflicts on every release, reconsider whether
   it's worth carrying.
4. **Patch obsolete?** If upstream now does what a patch does, drop the
   commit (`git rebase -i` locally) and mark it *dropped* in the ledger.
5. **Update PATCHES.md** (base version, status) in the same intake.

Test note: `extensions/calendar/backend` has an upstream test failure as of
v0.3.6 (`TestSerializeVEVENT_AllDay`, date-dependent). Compare any failure
against the untouched upstream tag before blaming a patch.

## Procedure: adding or changing a patch

1. `git switch -c feat/<name> alti`
2. Implement, with tests. `gofmt`, `go vet`, `go test -race` on touched packages.
3. Add or update the ledger entry in PATCHES.md.
4. Fold it into the stack: `git switch alti && git merge --ff-only feat/<name>`
   (rebase the topic branch first if needed), or amend the patch's existing commit.
5. Tag `v<upstream>-alti.<N+1>`, build, install, verify, smoke test, push.

Commit message: `<area>: <what>`, a body explaining why, and the
`Co-Authored-By` trailer when Claude wrote it.

## Security review checklist (every intake)

- [ ] **Message rendering:** `internal/email/sanitizer.go` allowlist,
  `EmailBody.svelte` iframe `sandbox` attribute and CSP meta. No new
  `allow-same-origin`, no broadened `script-src`/`img-src`.
- [ ] **Links and files:** `OpenURL` / `isAllowedProtocol` in `app/app.go`
  (http, https, mailto only), `validateOpenPath` in `app/attachment.go`.
- [ ] **TLS:** `internal/certificate` still verifies hostname and system
  chain first; no new `InsecureSkipVerify` without `VerifyConnection`.
- [ ] **Credentials and OAuth:** `internal/oauth2` (PKCE, state check),
  `internal/credentials`, `internal/crypto`, `internal/keyring`. No new
  storage locations, and no tokens or bodies in logs.
- [ ] **Network surface:** new outbound endpoints in the report. No
  telemetry, update checks or third-party calls.
- [ ] **Sandbox:** `finish-args` in upstream's Flathub manifest. Mirror any
  *reductions* into `alti/io.github.hkdb.Aerion.yml.in`; question any additions.
- [ ] **Dependencies:** go.mod and package-lock changes; `govulncheck` clean.
- [ ] **Local IPC and autostart:** `internal/ipc`, `internal/platform`.

## Smoke test (every build)

- [ ] About shows `v<new>-alti.N`.
- [ ] Vault prompt, inbox loads, new mail arrives.
- [ ] Open a message with remote images: they stay blocked.
- [ ] Gmail: a known multi-message conversation is grouped as in the Gmail web UI.
- [ ] Send a test message to yourself, then reply to it.
- [ ] Save an attachment (portal file chooser opens).
- [ ] Quit: `verify.sh` passes.

## Rollback

- **Previous fork build:** `sudo flatpak install --system --reinstall alti/dist/<previous>.flatpak`
  (keep the last two bundles in `alti/dist/`).
- **Back to the official Flathub build:**
  `sudo flatpak install --system --reinstall flathub io.github.hkdb.Aerion`.
  Fork schema columns are additive, so the official build opens the same
  database. That build has no custom OAuth client, so the account may need
  re-authorizing with the shipped client.
