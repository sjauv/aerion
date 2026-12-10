# Patch ledger

Base: upstream **v0.3.6**. Current fork release: none tagged yet (first will be `v0.3.6-alti.1`).

Patches in stack order (`git log --reverse v0.3.6..alti`). Update this file
in the same commit or intake that changes the stack.

| # | Commit subject | Status | Upstream files touched |
|---|---|---|---|
| 1 | fork: build-time version and version-less fork schema | carried | `app/state.go`, `internal/database/database.go` (1 call) |
| 2 | sync: group Gmail conversations by X-GM-THRID | carried | `internal/imap/pool.go`, `internal/message/store.go`, `internal/sync/engine.go`, `internal/sync/messages.go` |
| 3 | alti: fork maintenance protocol and build tooling | carried | none (new `alti/` directory only) |

## 1. Fork plumbing

- **Why:** fork builds must identify themselves (About dialog shows
  `0.3.6-alti.N`), and fork schema changes must not use numbered migrations
  (see MAINTAINING.md principle 5).
- **What:** `app.Version` const to var (set by `-ldflags` in the build);
  `internal/database/forkschema.go` applies `forkSchema` entries after
  `Migrate()`.
- **Drop when:** never, while we carry any schema patch or build our own.

## 2. Gmail thread IDs (X-GM-THRID)

- **Why:** Aerion threads by Message-ID/References only, so Gmail
  conversations split or merge differently from the Gmail web UI.
- **What:** a read-only side IMAP session (`internal/imap/gmthrid.go`) reads
  X-GM-THRID, because go-imap rejects the item and its maintainer declined
  Gmail extensions (emersion/go-imap#512, #759). `internal/sync/gmthreads.go`
  runs it at the end of each folder sync for servers advertising X-GM-EXT-1.
  `messages.gm_thrid` (fork schema) makes Gmail's grouping authoritative over
  header reconciliation.
- **Tests:** `internal/imap/gmthrid_test.go` (parser, fake server, auth
  failure, UIDVALIDITY), `internal/message/store_gmthread_test.go`,
  `internal/sync/gmthreads_test.go` (end to end over TLS).
- **Risk to watch:** an extra IMAP login per account when new mail arrives
  (the session is reused for 60 s). Gmail allows 15 concurrent connections;
  Aerion uses at most 5 plus this one.
- **Drop when:** upstream adds Gmail thread support, or go-imap gains
  X-GM-THRID (we would then fetch it on the pooled connection instead).

## 3. Fork tooling

- **What:** `alti/` (this ledger, MAINTAINING.md, build manifest and
  scripts). Additive only.
- **Drop when:** the fork is retired.

## Dropped patches

None yet.
