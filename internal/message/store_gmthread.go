package message

import (
	"fmt"
	"strconv"
)

// GmailThreadIDPrefix marks thread_id values that come from Gmail's
// X-GM-THRID rather than from Message-ID/References header chaining.
const GmailThreadIDPrefix = "gmthr:"

// GmailThreadKey returns the thread_id value used for a Gmail thread ID.
func GmailThreadKey(thrid uint64) string {
	return GmailThreadIDPrefix + strconv.FormatUint(thrid, 10)
}

// GetUIDsMissingGmailThread returns the UIDs in folderID that have no Gmail
// thread ID yet (new since the last pass, or never resolved).
func (s *Store) GetUIDsMissingGmailThread(folderID string) ([]uint32, error) {
	rows, err := s.db.Query(
		`SELECT uid FROM messages WHERE folder_id = ? AND gm_thrid IS NULL AND uid > 0`,
		folderID,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to query messages missing gmail thread: %w", err)
	}
	defer rows.Close()

	var uids []uint32
	for rows.Next() {
		var uid uint32
		if err := rows.Scan(&uid); err != nil {
			return nil, fmt.Errorf("failed to scan uid: %w", err)
		}
		uids = append(uids, uid)
	}
	return uids, rows.Err()
}

// SetGmailThreadIDs records Gmail thread IDs for messages in folderID, keyed
// by UID, and points their thread_id at the Gmail thread. Gmail's grouping
// then wins over header-based threading for those rows (UpdateThreadID and
// ReconcileThreads skip rows that have gm_thrid). Returns rows updated.
func (s *Store) SetGmailThreadIDs(folderID string, byUID map[uint32]uint64) (int, error) {
	if len(byUID) == 0 {
		return 0, nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("failed to begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.Prepare(
		`UPDATE messages SET gm_thrid = ?, thread_id = ? WHERE folder_id = ? AND uid = ?`,
	)
	if err != nil {
		return 0, fmt.Errorf("failed to prepare gmail thread update: %w", err)
	}
	defer stmt.Close()

	updated := 0
	for uid, thrid := range byUID {
		if thrid == 0 {
			continue
		}
		res, err := stmt.Exec(strconv.FormatUint(thrid, 10), GmailThreadKey(thrid), folderID, uid)
		if err != nil {
			return 0, fmt.Errorf("failed to set gmail thread for uid %d: %w", uid, err)
		}
		n, _ := res.RowsAffected()
		updated += int(n)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("failed to commit gmail thread update: %w", err)
	}
	return updated, nil
}
