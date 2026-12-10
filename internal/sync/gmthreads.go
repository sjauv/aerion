package sync

import (
	"context"
	gosync "sync"
	"time"

	imapPkg "github.com/hkdb/aerion/internal/imap"
)

// Gmail thread IDs.
//
// For servers advertising X-GM-EXT-1, conversations follow Gmail's own
// grouping (X-GM-THRID) instead of Message-ID/References chaining, so Aerion
// matches what the Gmail web UI shows. Header threading still runs first for
// every message; this pass then overrides thread_id for rows Gmail has
// resolved. Failure is never fatal: rows keep their header-based thread and
// are retried on a later sync.
//
// go-imap can't request X-GM-THRID, so the IDs come from a separate,
// read-only side session (imap.GmailThreadSession), one per account, reused
// across folders and closed after gmSessionIdle without use.

const (
	gmThreadChunk   = 500              // UIDs per UID FETCH
	gmSessionIdle   = 60 * time.Second // close the side session after this long unused
	gmDialBackoff   = 5 * time.Minute  // after a connect/auth failure
	gmFetchBackoff  = 1 * time.Minute  // after a mid-session failure
	gmMaxPerSyncUID = 20000            // bound one pass; the rest continue next sync
)

type gmSession struct {
	mu         gosync.Mutex
	s          *imapPkg.GmailThreadSession
	gen        uint64
	retryAfter time.Time
}

type gmThreadSessions struct {
	mu        gosync.Mutex
	byAccount map[string]*gmSession
}

func (g *gmThreadSessions) get(accountID string) *gmSession {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.byAccount == nil {
		g.byAccount = map[string]*gmSession{}
	}
	s := g.byAccount[accountID]
	if s == nil {
		s = &gmSession{}
		g.byAccount[accountID] = s
	}
	return s
}

// closeLocked closes the side session. Caller holds sess.mu.
func (sess *gmSession) closeLocked() {
	if sess.s != nil {
		_ = sess.s.Close()
		sess.s = nil
	}
	sess.gen++
}

// armIdleCloseLocked schedules the session to close after gmSessionIdle
// unless it is used again first. Caller holds sess.mu.
func (sess *gmSession) armIdleCloseLocked() {
	sess.gen++
	gen := sess.gen
	time.AfterFunc(gmSessionIdle, func() {
		sess.mu.Lock()
		defer sess.mu.Unlock()
		if sess.gen == gen {
			sess.closeLocked()
		}
	})
}

// assignGmailThreadIDs resolves Gmail thread IDs for messages in folder that
// don't have one yet. Called at the end of SyncMessages, under the folder
// lock, only when the server advertises X-GM-EXT-1.
func (e *Engine) assignGmailThreadIDs(ctx context.Context, accountID, folderID, path string, uidValidity uint32) {
	uids, err := e.messageStore.GetUIDsMissingGmailThread(folderID)
	if err != nil {
		e.log.Warn().Err(err).Str("folder", path).Msg("Gmail threads: failed to list unresolved messages")
		return
	}
	if len(uids) == 0 {
		return
	}
	if len(uids) > gmMaxPerSyncUID {
		uids = uids[:gmMaxPerSyncUID]
	}

	sess := e.gmThreads.get(accountID)
	sess.mu.Lock()
	defer sess.mu.Unlock()

	if time.Now().Before(sess.retryAfter) {
		return
	}

	if sess.s == nil {
		cfg, err := e.pool.ClientConfigFor(accountID)
		if err != nil {
			sess.retryAfter = time.Now().Add(gmDialBackoff)
			e.log.Warn().Err(err).Msg("Gmail threads: no connection settings, keeping header threading")
			return
		}
		s, err := imapPkg.DialGmailThreadSession(*cfg)
		if err != nil {
			sess.retryAfter = time.Now().Add(gmDialBackoff)
			e.log.Warn().Err(err).Msg("Gmail threads: side session failed, keeping header threading")
			return
		}
		sess.s = s
	}

	start := time.Now()
	updated := 0
	for i := 0; i < len(uids); i += gmThreadChunk {
		if ctx.Err() != nil {
			break
		}
		end := min(i+gmThreadChunk, len(uids))
		ids, err := sess.s.FetchThreadIDs(path, uidValidity, uids[i:end])
		if err != nil {
			sess.closeLocked()
			sess.retryAfter = time.Now().Add(gmFetchBackoff)
			e.log.Warn().Err(err).Str("folder", path).Msg("Gmail threads: fetch failed, will retry on a later sync")
			return
		}
		n, err := e.messageStore.SetGmailThreadIDs(folderID, ids)
		if err != nil {
			e.log.Warn().Err(err).Str("folder", path).Msg("Gmail threads: failed to store thread IDs")
			break
		}
		updated += n
	}
	sess.armIdleCloseLocked()

	e.log.Debug().
		Str("folder", path).
		Int("requested", len(uids)).
		Int("updated", updated).
		Dur("elapsed", time.Since(start)).
		Msg("Gmail threads: resolved")
}
