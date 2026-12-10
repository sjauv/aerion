package message

import (
	"testing"
	"time"
)

func threadIDOf(t *testing.T, s *Store, id string) string {
	t.Helper()
	var tid string
	if err := s.db.QueryRow(`SELECT COALESCE(thread_id, '') FROM messages WHERE id = ?`, id).Scan(&tid); err != nil {
		t.Fatalf("read thread_id of %s: %v", id, err)
	}
	return tid
}

func createMsg(t *testing.T, s *Store, accountID, folderID, id string, uid uint32, msgID, inReplyTo string) *Message {
	t.Helper()
	m := &Message{
		ID: id, AccountID: accountID, FolderID: folderID, UID: uid,
		MessageID: msgID, InReplyTo: inReplyTo, ThreadID: msgID, Date: time.Now(),
	}
	if err := s.Create(m); err != nil {
		t.Fatalf("Create %s: %v", id, err)
	}
	return m
}

func TestGmailThreadIDs_SetAndMissing(t *testing.T) {
	s, accountID, folderID := newBodyFailedTestStore(t)
	createMsg(t, s, accountID, folderID, "a", 1, "<a@x>", "")
	createMsg(t, s, accountID, folderID, "b", 2, "<b@x>", "")
	createMsg(t, s, accountID, folderID, "c", 3, "<c@x>", "")

	missing, err := s.GetUIDsMissingGmailThread(folderID)
	if err != nil || len(missing) != 3 {
		t.Fatalf("missing = %v, %v; want 3 uids", missing, err)
	}

	// Gmail groups a and b (e.g. same subject and participants, no References).
	n, err := s.SetGmailThreadIDs(folderID, map[uint32]uint64{1: 500, 2: 500, 99: 7})
	if err != nil || n != 2 {
		t.Fatalf("SetGmailThreadIDs = %d, %v; want 2 rows (uid 99 absent)", n, err)
	}
	if threadIDOf(t, s, "a") != "gmthr:500" || threadIDOf(t, s, "b") != "gmthr:500" {
		t.Fatalf("a/b not grouped under the Gmail thread: %q %q", threadIDOf(t, s, "a"), threadIDOf(t, s, "b"))
	}
	missing, _ = s.GetUIDsMissingGmailThread(folderID)
	if len(missing) != 1 || missing[0] != 3 {
		t.Fatalf("missing after set = %v, want [3]", missing)
	}
}

// Header-based threading must not undo Gmail's grouping.
func TestGmailThreadIDs_AuthoritativeOverHeaderThreading(t *testing.T) {
	s, accountID, folderID := newBodyFailedTestStore(t)
	orig := createMsg(t, s, accountID, folderID, "orig", 1, "<orig@x>", "")
	reply := createMsg(t, s, accountID, folderID, "reply", 2, "<reply@x>", "<orig@x>")

	// Gmail split the reply into its own thread (e.g. subject changed).
	if _, err := s.SetGmailThreadIDs(folderID, map[uint32]uint64{1: 100, 2: 200}); err != nil {
		t.Fatal(err)
	}

	if err := s.UpdateThreadID(reply.ID, "orig@x"); err != nil {
		t.Fatal(err)
	}
	if got := threadIDOf(t, s, "reply"); got != "gmthr:200" {
		t.Fatalf("UpdateThreadID overrode Gmail thread: %q", got)
	}

	if _, err := s.ReconcileThreads(accountID, orig.MessageID, "something-else"); err != nil {
		t.Fatal(err)
	}
	if err := s.ReconcileThreadsForNewMessage(accountID, reply.ID, reply.MessageID, "gmthr:200", reply.InReplyTo); err != nil {
		t.Fatal(err)
	}
	if got := threadIDOf(t, s, "reply"); got != "gmthr:200" {
		t.Fatalf("reconciliation overrode Gmail thread: %q", got)
	}
}

// Non-Gmail rows (gm_thrid NULL) keep the existing header behaviour.
func TestGmailThreadIDs_HeaderThreadingUnchangedWithoutGmail(t *testing.T) {
	s, accountID, folderID := newBodyFailedTestStore(t)
	createMsg(t, s, accountID, folderID, "orig", 1, "<orig@x>", "")
	reply := createMsg(t, s, accountID, folderID, "reply", 2, "<reply@x>", "<orig@x>")

	if err := s.ReconcileThreadsForNewMessage(accountID, reply.ID, reply.MessageID, reply.ThreadID, reply.InReplyTo); err != nil {
		t.Fatal(err)
	}
	if got := threadIDOf(t, s, "reply"); got != "orig@x" {
		t.Fatalf("header threading changed for non-Gmail rows: %q", got)
	}
}

// A reused UID (stale row replaced by a different message) must not inherit
// the old message's Gmail thread.
func TestGmailThreadIDs_UpsertClearsStaleThread(t *testing.T) {
	s, accountID, folderID := newBodyFailedTestStore(t)
	createMsg(t, s, accountID, folderID, "old", 1, "<old@x>", "")
	if _, err := s.SetGmailThreadIDs(folderID, map[uint32]uint64{1: 100}); err != nil {
		t.Fatal(err)
	}

	m := &Message{ID: "new", AccountID: accountID, FolderID: folderID, UID: 1,
		MessageID: "<new@x>", ThreadID: "<new@x>", Date: time.Now()}
	if err := s.Upsert(m); err != nil {
		t.Fatal(err)
	}
	if got := threadIDOf(t, s, "new"); got != "<new@x>" {
		t.Fatalf("thread_id after upsert = %q", got)
	}
	missing, _ := s.GetUIDsMissingGmailThread(folderID)
	if len(missing) != 1 || missing[0] != 1 {
		t.Fatalf("upserted row should need a fresh Gmail thread lookup, missing = %v", missing)
	}
}
