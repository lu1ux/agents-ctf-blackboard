// Package store owns the SQLite database: schema, connection, and one file
// per domain with the queries that domain needs.
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	// Pure-Go SQLite driver; CGO_ENABLED=0 builds stay portable.
	_ "modernc.org/sqlite"
)

//go:embed schema.sql
var schemaSQL string

// Store wraps the database handle and the artifact root.
type Store struct {
	db           *sql.DB
	ArtifactsDir string
}

// Open opens (creating if needed) the SQLite file at path, applies pragmas
// and migrations, and prepares the artifacts directory.
func Open(path, artifactsDir string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("数据库路径为空")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("创建数据目录失败: %w", err)
	}
	dsn := buildDSN(path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("打开数据库失败: %w", err)
	}
	// One connection serializes everything: no SQLITE_BUSY under WAL, and
	// our transactions are all short. Every helper must drain rows before
	// returning so the single connection is never held across calls.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)

	s := &Store{db: db, ArtifactsDir: artifactsDir}
	if err := s.migrate(context.Background()); err != nil {
		_ = db.Close()
		return nil, err
	}
	if artifactsDir != "" {
		if err := os.MkdirAll(filepath.Join(artifactsDir, "tmp"), 0o700); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("创建附件目录失败: %w", err)
		}
	}
	return s, nil
}

// OpenTemp opens a throwaway file-backed store for tests.
func OpenTemp(dir string) (*Store, error) {
	if dir == "" {
		var err error
		dir, err = os.MkdirTemp("", "actfbb-test-")
		if err != nil {
			return nil, err
		}
	}
	return Open(filepath.Join(dir, "test.db"), filepath.Join(dir, "artifacts"))
}

func buildDSN(path string) string {
	// _txlock=immediate makes every db.BeginTx issue BEGIN IMMEDIATE so a
	// read-then-write transaction takes the write lock up front.
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_txlock", "immediate")
	if path == ":memory:" {
		return "file:actfbb-mem?" + q.Encode()
	}
	return "file:" + path + "?" + q.Encode()
}

func (s *Store) migrate(ctx context.Context) error {
	for _, stmt := range splitStatements(schemaSQL) {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("迁移失败: %w\n%s", err, firstLine(stmt))
		}
	}
	// Additive migrations for databases created before a column existed.
	// "duplicate column name" means it is already there.
	for _, alter := range []string{
		`ALTER TABLE users ADD COLUMN password_enc TEXT NOT NULL DEFAULT ''`,
	} {
		if _, err := s.db.ExecContext(ctx, alter); err != nil && !strings.Contains(err.Error(), "duplicate column") {
			return fmt.Errorf("迁移失败: %w", err)
		}
	}
	return nil
}

func splitStatements(schema string) []string {
	var out []string
	for _, part := range strings.Split(schema, ";") {
		if strings.TrimSpace(stripComments(part)) == "" {
			continue
		}
		out = append(out, part)
	}
	return out
}

func stripComments(s string) string {
	var b strings.Builder
	for _, line := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(line); strings.HasPrefix(t, "--") {
			continue
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String()
}

func firstLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(line); t != "" && !strings.HasPrefix(t, "--") {
			if len(t) > 60 {
				return t[:60] + "…"
			}
			return t
		}
	}
	return s
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// DB exposes the handle for the service layer's transaction orchestration.
func (s *Store) DB() *sql.DB { return s.db }

// Begin starts an IMMEDIATE transaction (see buildDSN).
func (s *Store) Begin(ctx context.Context) (*sql.Tx, error) {
	return s.db.BeginTx(ctx, nil)
}

// Now returns the canonical timestamp format used everywhere.
func Now() string { return time.Now().UTC().Format(time.RFC3339Nano) }

// ParseTime is the inverse of Now; zero time on garbage input.
func ParseTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// NewID returns 16 hex chars from crypto/rand.
func NewID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

// NullTime maps a nullable TEXT timestamp column.
type NullTime sql.NullString

// Val returns the timestamp or "" when NULL.
func (n NullTime) Val() string {
	if !n.Valid {
		return ""
	}
	return n.String
}

// IsZero reports whether the column was NULL.
func (n NullTime) IsZero() bool { return !n.Valid }
