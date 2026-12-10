package database

import "fmt"

// Fork schema (sjauv/aerion).
//
// Schema additions carried by this fork live here, NOT in the numbered
// migrations list. Migrate() tracks progress as MAX(version), so a fork
// migration numbered N would collide with upstream's own future migration N
// (one of the two would silently never run), and a higher version number
// would make upstream builds refuse the database (ErrSchemaTooNew), which
// blocks rolling back to the official build.
//
// Rules for entries:
//   - additive only (new nullable columns, indexes), so upstream builds that
//     don't know about them keep working on the same database;
//   - idempotent: checked against the live schema on every start;
//   - never touch upstream-owned columns or data.

type forkColumn struct {
	table, column, ddl string
	indexes            []string
}

var forkSchema = []forkColumn{
	{
		// Gmail thread ID (X-GM-THRID, decimal). See internal/sync/gmthreads.go.
		table:  "messages",
		column: "gm_thrid",
		ddl:    `ALTER TABLE messages ADD COLUMN gm_thrid TEXT`,
		indexes: []string{
			`CREATE INDEX IF NOT EXISTS idx_messages_folder_gm_thrid_missing
				ON messages(folder_id, uid) WHERE gm_thrid IS NULL`,
		},
	},
}

// ensureForkSchema applies forkSchema to the live database. Safe to run on
// every start.
func (db *DB) ensureForkSchema() error {
	for _, fc := range forkSchema {
		has, err := db.hasColumn(fc.table, fc.column)
		if err != nil {
			return err
		}
		if !has {
			if _, err := db.Exec(fc.ddl); err != nil {
				return fmt.Errorf("fork schema: add %s.%s: %w", fc.table, fc.column, err)
			}
		}
		for _, idx := range fc.indexes {
			if _, err := db.Exec(idx); err != nil {
				return fmt.Errorf("fork schema: index on %s.%s: %w", fc.table, fc.column, err)
			}
		}
	}
	return nil
}

func (db *DB) hasColumn(table, column string) (bool, error) {
	rows, err := db.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return false, fmt.Errorf("fork schema: inspect %s: %w", table, err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return false, err
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}
