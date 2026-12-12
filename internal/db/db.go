// Package db opens SQLite databases and runs embedded migrations.
package db

import (
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"os"
	"strings"

	_ "modernc.org/sqlite"
)

//go:embed migrations/tenant/*.sql
var tenantMigrations embed.FS

//go:embed migrations/system/*.sql
var systemMigrations embed.FS

// Open opens the SQLite database at path, applies the connection pragmas
// (journal_mode=WAL, synchronous=NORMAL, foreign_keys=ON, busy_timeout=5000)
// and runs the embedded tenant migrations in order.
func Open(path string) (*sql.DB, error) {
	return open(path, tenantMigrations, "migrations/tenant", "tenant")
}

// OpenSystem opens the system SQLite database at path, applies the same
// connection pragmas as Open, and runs only the embedded system
// migrations in order.
func OpenSystem(path string) (*sql.DB, error) {
	return open(path, systemMigrations, "migrations/system", "system")
}

// OpenExisting opens an existing SQLite database at path WITHOUT
// running migrations (Task F6 restore validation): the caller
// inspects the file exactly as it arrived — header, integrity,
// schema version — before deciding whether it may replace a live
// tenant database. Migrating first would hide a future/foreign
// schema behind our own migrations. foreign_keys and busy_timeout
// match Open; journal mode is left as the file declares it, so a
// standalone snapshot file is not rewritten by being inspected.
func OpenExisting(path string) (*sql.DB, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("existing database: %w", err)
	}
	dsn := "file:" + path +
		"?_pragma=foreign_keys(ON)" +
		"&_pragma=busy_timeout(5000)"
	sqldb, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open existing database: %w", err)
	}
	if err := sqldb.Ping(); err != nil {
		sqldb.Close()
		return nil, fmt.Errorf("ping existing database: %w", err)
	}
	return sqldb, nil
}

// open opens the SQLite database at path with the standard pragmas and
// runs the migrations rooted at dir inside the embedded migrations
// filesystem, using the shared migrate runner.
func open(path string, migrations embed.FS, dir, label string) (*sql.DB, error) {
	// _txlock=immediate (Task 38): every transaction in this codebase
	// is a write transaction (check-then-insert limits, guarded
	// updates), so BEGIN IMMEDIATE takes the write lock up front and
	// the check cannot race a second writer; busy_timeout queues
	// contenders instead of failing the upgrade mid-transaction
	// (SQLITE_BUSY_SNAPSHOT). No read-only transactions exist, and
	// bcrypt runs outside transactions, so the lock is never held
	// across slow work.
	dsn := "file:" + path +
		"?_txlock=immediate" +
		"&_pragma=journal_mode(WAL)" +
		"&_pragma=synchronous(NORMAL)" +
		"&_pragma=foreign_keys(ON)" +
		"&_pragma=busy_timeout(5000)"
	sqldb, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	if err := sqldb.Ping(); err != nil {
		sqldb.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	migDir, err := fs.Sub(migrations, dir)
	if err != nil {
		sqldb.Close()
		return nil, fmt.Errorf("%s migrations directory: %w", label, err)
	}
	if err := migrate(sqldb, migDir); err != nil {
		sqldb.Close()
		return nil, err
	}
	return sqldb, nil
}

// migrate applies every *.sql file in dir, in filename order, skipping
// versions already recorded in schema_migrations. Each migration runs in
// its own transaction together with recording its version, so a failed
// migration leaves no partial state. dir is a filesystem whose root is
// the migration directory, so a second directory (e.g. system migrations)
// can be run by passing a different fs.FS.
func migrate(sqldb *sql.DB, dir fs.FS) error {
	entries, err := fs.ReadDir(dir, ".")
	if err != nil {
		return fmt.Errorf("read migrations: %w", err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		version := strings.TrimSuffix(entry.Name(), ".sql")
		applied, err := isApplied(sqldb, version)
		if err != nil {
			return err
		}
		if applied {
			continue
		}
		statements, err := fs.ReadFile(dir, entry.Name())
		if err != nil {
			return fmt.Errorf("read migration %s: %w", version, err)
		}
		tx, err := sqldb.Begin()
		if err != nil {
			return fmt.Errorf("begin migration %s: %w", version, err)
		}
		if _, err := tx.Exec(string(statements)); err != nil {
			tx.Rollback()
			return fmt.Errorf("apply migration %s: %w", version, err)
		}
		if _, err := tx.Exec("INSERT INTO schema_migrations (version) VALUES (?)", version); err != nil {
			tx.Rollback()
			return fmt.Errorf("record migration %s: %w", version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration %s: %w", version, err)
		}
	}
	return nil
}

// isApplied reports whether version is recorded in schema_migrations.
// It returns false (with no error) when the table does not exist yet,
// which is the case before 001_init has run.
func isApplied(sqldb *sql.DB, version string) (bool, error) {
	var tableCount int
	err := sqldb.QueryRow(
		"SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'schema_migrations'",
	).Scan(&tableCount)
	if err != nil {
		return false, fmt.Errorf("check schema_migrations table: %w", err)
	}
	if tableCount == 0 {
		return false, nil
	}
	var count int
	err = sqldb.QueryRow(
		"SELECT COUNT(*) FROM schema_migrations WHERE version = ?", version,
	).Scan(&count)
	if err != nil {
		return false, fmt.Errorf("check applied migration %s: %w", version, err)
	}
	return count > 0, nil
}
