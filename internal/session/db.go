package session

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/panjie/mods/internal/approval"
	"github.com/panjie/mods/internal/proto"
	"modernc.org/sqlite"
)

var (
	ErrNoMatches   = errors.New("no sessions found")
	ErrManyMatches = errors.New("multiple sessions matched the input")
)

func handleSqliteErr(err error) error {
	sqerr := &sqlite.Error{}
	if errors.As(err, &sqerr) {
		return fmt.Errorf(
			"%w: %s",
			sqerr,
			sqlite.ErrorCodeString[sqerr.Code()],
		)
	}
	return err
}

func MigrateDefaultStorage(sessionDir string) error {
	oldDir := filepath.Join(filepath.Dir(sessionDir), "conversations")
	oldDB := filepath.Join(oldDir, "mods.db")
	newDB := filepath.Join(sessionDir, "mods.db")

	if _, err := os.Stat(newDB); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("stat session db: %w", err)
	}
	if _, err := os.Stat(oldDB); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("stat legacy session db: %w", err)
	}
	if err := os.MkdirAll(sessionDir, 0o700); err != nil { //nolint:mnd
		return fmt.Errorf("create session dir: %w", err)
	}
	// Move WAL/-shm companions BEFORE the main DB. The main .db file is
	// self-consistent without them, but a -wal orphaned at the old path while
	// the main DB moves would discard uncheckpointed transactions, which can
	// include recently-saved approval rules. Because this function early-
	// returns when newDB already exists, the old main-first ordering was
	// unrecoverable on a companion-move failure (the next run would see newDB
	// and skip the orphaned WAL). Companions-first leaves a still-openable
	// main DB at the old path on partial failure, so the next run retries.
	for _, suffix := range []string{"-wal", "-shm"} {
		oldCompanion := oldDB + suffix
		newCompanion := newDB + suffix
		if err := os.Rename(oldCompanion, newCompanion); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("move legacy session db companion: %w", err)
		}
	}
	if err := os.Rename(oldDB, newDB); err != nil {
		return fmt.Errorf("move legacy session db: %w", err)
	}
	return nil
}

// schemaVersion advances whenever the on-disk schema changes. Version zero
// identifies databases written before versioned migrations were introduced.
const schemaVersion = 3

const (
	sessionBlobThreshold = 4096
	sessionBlobPrefix    = "\x00mods-blob:"
)

func Open(ds string) (*DB, error) {
	db, err := sqlx.Open("sqlite", ds)
	if err != nil {
		return nil, fmt.Errorf(
			"could not create db: %w",
			handleSqliteErr(err),
		)
	}
	initialized := false
	defer func() {
		if !initialized {
			_ = db.Close()
		}
	}()
	if err := db.Ping(); err != nil {
		return nil, fmt.Errorf(
			"could not ping db: %w",
			handleSqliteErr(err),
		)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA busy_timeout = 5000`); err != nil {
		return nil, fmt.Errorf("could not set busy timeout: %w", err)
	}
	if ds != ":memory:" && !strings.Contains(ds, "mode=memory") && !strings.Contains(ds, "mode=ro") {
		_, _ = db.Exec(`PRAGMA journal_mode = WAL`)
	}
	if _, err := db.Exec(`PRAGMA foreign_keys = ON`); err != nil {
		return nil, fmt.Errorf("could not enable foreign keys: %w", err)
	}
	var version int
	if err := db.Get(&version, "PRAGMA user_version"); err != nil {
		return nil, fmt.Errorf("read schema version: %w", err)
	}
	if version > schemaVersion {
		return nil, fmt.Errorf("database schema version %d is newer than supported version %d", version, schemaVersion)
	}
	if version == schemaVersion {
		initialized = true
		return &DB{db: db}, nil
	}
	if err := migrateLegacySessionSchema(db); err != nil {
		return nil, fmt.Errorf("could not migrate db: %w", err)
	}
	if _, err := db.Exec(`
		CREATE TABLE
		  IF NOT EXISTS sessions (
		    id string NOT NULL PRIMARY KEY,
		    title string NOT NULL,
		    updated_at datetime NOT NULL DEFAULT (strftime ('%Y-%m-%d %H:%M:%f', 'now')),
		    CHECK (id <> ''),
		    CHECK (title <> '')
		  )
	`); err != nil {
		return nil, fmt.Errorf("could not migrate db: %w", err)
	}
	if _, err := db.Exec(`
		CREATE INDEX IF NOT EXISTS idx_session_id ON sessions (id)
	`); err != nil {
		return nil, fmt.Errorf("could not migrate db: %w", err)
	}
	if _, err := db.Exec(`
		CREATE INDEX IF NOT EXISTS idx_session_title ON sessions (title)
	`); err != nil {
		return nil, fmt.Errorf("could not migrate db: %w", err)
	}
	if _, err := db.Exec(`
		CREATE INDEX IF NOT EXISTS idx_session_updated_at ON sessions (updated_at DESC)
	`); err != nil {
		return nil, fmt.Errorf("could not migrate db: %w", err)
	}

	hasModel, err := hasColumn(db, "sessions", "model")
	if err != nil {
		return nil, fmt.Errorf("could not inspect db schema: %w", err)
	}
	if !hasModel {
		if _, err := db.Exec(`
			ALTER TABLE sessions ADD COLUMN model string
		`); err != nil {
			return nil, fmt.Errorf("could not migrate db: %w", err)
		}
	}
	hasAPI, err := hasColumn(db, "sessions", "api")
	if err != nil {
		return nil, fmt.Errorf("could not inspect db schema: %w", err)
	}
	if !hasAPI {
		if _, err := db.Exec(`
			ALTER TABLE sessions ADD COLUMN api string
		`); err != nil {
			return nil, fmt.Errorf("could not migrate db: %w", err)
		}
	}
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS session_messages (
			session_id string NOT NULL PRIMARY KEY,
			messages blob NOT NULL,
			FOREIGN KEY (session_id) REFERENCES sessions (id) ON DELETE CASCADE
		)
	`); err != nil {
		return nil, fmt.Errorf("could not migrate db: %w", err)
	}
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS approval_rules (
			session_id string NOT NULL,
			scope_kind string NOT NULL DEFAULT '',
			scope_value string NOT NULL DEFAULT '',
			rule_type string NOT NULL,
			tool_name string NOT NULL,
			pattern string NOT NULL DEFAULT '',
			paths string NOT NULL DEFAULT '',
			origins string NOT NULL DEFAULT '',
			mode string NOT NULL DEFAULT '',
			created_at datetime NOT NULL DEFAULT (strftime ('%Y-%m-%d %H:%M:%f', 'now')),
			PRIMARY KEY (session_id, scope_kind, scope_value, rule_type, tool_name, pattern, paths, origins, mode),
			FOREIGN KEY (session_id) REFERENCES sessions (id) ON DELETE CASCADE
		)
	`); err != nil {
		return nil, fmt.Errorf("could not migrate db: %w", err)
	}
	hasScopeKind, err := hasColumn(db, "approval_rules", "scope_kind")
	if err != nil {
		return nil, fmt.Errorf("could not inspect db schema: %w", err)
	}
	hasScopeValue, err := hasColumn(db, "approval_rules", "scope_value")
	if err != nil {
		return nil, fmt.Errorf("could not inspect db schema: %w", err)
	}
	if !hasScopeKind || !hasScopeValue {
		if err := migrateApprovalRulesScope(db); err != nil {
			return nil, fmt.Errorf("could not migrate db: %w", err)
		}
	}
	hasPaths, err := hasColumn(db, "approval_rules", "paths")
	if err != nil {
		return nil, fmt.Errorf("could not inspect db schema: %w", err)
	}
	if !hasPaths {
		if err := migrateApprovalRulesPaths(db); err != nil {
			return nil, fmt.Errorf("could not migrate db: %w", err)
		}
	}
	hasMode, err := hasColumn(db, "approval_rules", "mode")
	if err != nil {
		return nil, fmt.Errorf("could not inspect db schema: %w", err)
	}
	if !hasMode {
		if err := migrateApprovalRulesMode(db); err != nil {
			return nil, fmt.Errorf("could not migrate db: %w", err)
		}
	}
	hasOrigins, err := hasColumn(db, "approval_rules", "origins")
	if err != nil {
		return nil, fmt.Errorf("could not inspect db schema: %w", err)
	}
	if !hasOrigins {
		if err := migrateApprovalRulesOrigins(db); err != nil {
			return nil, fmt.Errorf("could not migrate db: %w", err)
		}
	}

	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS context_summaries (
		session_id TEXT PRIMARY KEY REFERENCES sessions(id) ON DELETE CASCADE,
		snapshot BLOB NOT NULL
	)`); err != nil {
		return nil, fmt.Errorf("migrate context summaries: %w", err)
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS session_blobs (
		sha256 TEXT PRIMARY KEY,
		data BLOB NOT NULL
	)`); err != nil {
		return nil, fmt.Errorf("migrate session blobs: %w", err)
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS session_blob_refs (
		session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
		sha256 TEXT NOT NULL,
		PRIMARY KEY (session_id, sha256)
	)`); err != nil {
		return nil, fmt.Errorf("migrate session blob refs: %w", err)
	}
	// Record success last: failed/partial migrations retain their old version and
	// retry the existing idempotent, column-guarded migration path next time.
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", schemaVersion)); err != nil {
		return nil, fmt.Errorf("record schema version: %w", err)
	}
	initialized = true
	return &DB{db: db}, nil
}

// schemaQuerier is satisfied by both *sqlx.DB and *sqlx.Tx so schema-introspection
// guards can run inside a transaction. This is required because Open caps the
// connection pool at one (SetMaxOpenConns(1)): a *sqlx.DB guard query issued
// while a *sqlx.Tx holds the sole connection would deadlock, so guards must
// execute on the tx itself.
type schemaQuerier interface {
	Get(dest any, query string, args ...any) error
	Rebind(query string) string
}

func hasColumn(q schemaQuerier, table, col string) (bool, error) {
	var count int
	if err := q.Get(&count, q.Rebind(`
		SELECT count(*)
		FROM pragma_table_info(?) c
		WHERE c.name = ?
	`), table, col); err != nil {
		return false, fmt.Errorf("inspect column %s.%s: %w", table, col, err)
	}
	return count > 0, nil
}

func tableExists(q schemaQuerier, table string) (bool, error) {
	var count int
	if err := q.Get(&count, q.Rebind(`
		SELECT count(*)
		FROM sqlite_master
		WHERE type = 'table' AND name = ?
	`), table); err != nil {
		return false, fmt.Errorf("inspect table %s: %w", table, err)
	}
	return count > 0, nil
}

func migrateLegacySessionSchema(db *sqlx.DB) error {
	// Run all legacy rename ALTERs in a single transaction so the migration
	// is atomic: a crash or mid-migration failure leaves the DB either fully
	// migrated or fully unmigrated, never half-renamed. SQLite supports
	// transactional DDL. Guards run on the tx itself because Open sets
	// SetMaxOpenConns(1); a *sqlx.DB guard query would deadlock against the
	// connection held by this tx.
	tx, err := db.Beginx()
	if err != nil {
		return fmt.Errorf("begin legacy schema migration: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // no-op after Commit

	conversationsTable, err := tableExists(tx, "conversations")
	if err != nil {
		return err
	}
	sessionsTable, err := tableExists(tx, "sessions")
	if err != nil {
		return err
	}
	if conversationsTable && !sessionsTable {
		if _, err := tx.Exec(`ALTER TABLE conversations RENAME TO sessions`); err != nil {
			return fmt.Errorf("rename conversations table: %w", err)
		}
	}
	conversationMessagesTable, err := tableExists(tx, "conversation_messages")
	if err != nil {
		return err
	}
	sessionMessagesTable, err := tableExists(tx, "session_messages")
	if err != nil {
		return err
	}
	if conversationMessagesTable && !sessionMessagesTable {
		if _, err := tx.Exec(`ALTER TABLE conversation_messages RENAME TO session_messages`); err != nil {
			return fmt.Errorf("rename conversation_messages table: %w", err)
		}
		sessionMessagesTable = true
	}
	if sessionMessagesTable {
		hasConversationID, err := hasColumn(tx, "session_messages", "conversation_id")
		if err != nil {
			return err
		}
		hasSessionID, err := hasColumn(tx, "session_messages", "session_id")
		if err != nil {
			return err
		}
		if hasConversationID && !hasSessionID {
			if _, err := tx.Exec(`ALTER TABLE session_messages RENAME COLUMN conversation_id TO session_id`); err != nil {
				return fmt.Errorf("rename session_messages column: %w", err)
			}
		}
	}
	approvalRulesTable, err := tableExists(tx, "approval_rules")
	if err != nil {
		return err
	}
	if approvalRulesTable {
		hasConversationID, err := hasColumn(tx, "approval_rules", "conversation_id")
		if err != nil {
			return err
		}
		hasSessionID, err := hasColumn(tx, "approval_rules", "session_id")
		if err != nil {
			return err
		}
		if hasConversationID && !hasSessionID {
			if _, err := tx.Exec(`ALTER TABLE approval_rules RENAME COLUMN conversation_id TO session_id`); err != nil {
				return fmt.Errorf("rename approval_rules column: %w", err)
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit legacy schema migration: %w", err)
	}
	return nil
}

func migrateApprovalRulesScope(db *sqlx.DB) error {
	return migrateApprovalRulesReplaceTable(db, `
		CREATE TABLE approval_rules_migration_tmp (
			session_id string NOT NULL,
			scope_kind string NOT NULL DEFAULT '',
			scope_value string NOT NULL DEFAULT '',
			rule_type string NOT NULL,
			tool_name string NOT NULL,
			pattern string NOT NULL DEFAULT '',
			created_at datetime NOT NULL DEFAULT (strftime ('%Y-%m-%d %H:%M:%f', 'now')),
			PRIMARY KEY (session_id, scope_kind, scope_value, rule_type, tool_name, pattern),
			FOREIGN KEY (session_id) REFERENCES sessions (id) ON DELETE CASCADE
		)
	`, `
		INSERT INTO approval_rules_migration_tmp
			(session_id, scope_kind, scope_value, rule_type, tool_name, pattern, created_at)
		SELECT session_id, '', '', rule_type, tool_name, pattern, created_at
		FROM approval_rules
	`)
}

func migrateApprovalRulesPaths(db *sqlx.DB) error {
	return migrateApprovalRulesReplaceTable(db, `
		CREATE TABLE approval_rules_migration_tmp (
			session_id string NOT NULL,
			scope_kind string NOT NULL DEFAULT '',
			scope_value string NOT NULL DEFAULT '',
			rule_type string NOT NULL,
			tool_name string NOT NULL,
			pattern string NOT NULL DEFAULT '',
			paths string NOT NULL DEFAULT '',
			created_at datetime NOT NULL DEFAULT (strftime ('%Y-%m-%d %H:%M:%f', 'now')),
			PRIMARY KEY (session_id, scope_kind, scope_value, rule_type, tool_name, pattern, paths),
			FOREIGN KEY (session_id) REFERENCES sessions (id) ON DELETE CASCADE
		)
	`, `
		INSERT INTO approval_rules_migration_tmp
			(session_id, scope_kind, scope_value, rule_type, tool_name, pattern, paths, created_at)
		SELECT session_id, scope_kind, scope_value, rule_type, tool_name, pattern, '', created_at
		FROM approval_rules
	`)
}

// migrateApprovalRulesMode adds the mode column to approval_rules and folds it
// into the primary key. Existing rows are copied with an empty mode; the
// current write-only policy intentionally treats those historical rows as
// non-authorizing.
func migrateApprovalRulesMode(db *sqlx.DB) error {
	return migrateApprovalRulesReplaceTable(db, `
		CREATE TABLE approval_rules_migration_tmp (
			session_id string NOT NULL,
			scope_kind string NOT NULL DEFAULT '',
			scope_value string NOT NULL DEFAULT '',
			rule_type string NOT NULL,
			tool_name string NOT NULL,
			pattern string NOT NULL DEFAULT '',
			paths string NOT NULL DEFAULT '',
			mode string NOT NULL DEFAULT '',
			created_at datetime NOT NULL DEFAULT (strftime ('%Y-%m-%d %H:%M:%f', 'now')),
			PRIMARY KEY (session_id, scope_kind, scope_value, rule_type, tool_name, pattern, paths, mode),
			FOREIGN KEY (session_id) REFERENCES sessions (id) ON DELETE CASCADE
		)
	`, `
		INSERT INTO approval_rules_migration_tmp
			(session_id, scope_kind, scope_value, rule_type, tool_name, pattern, paths, mode, created_at)
		SELECT session_id, scope_kind, scope_value, rule_type, tool_name, pattern, paths, '', created_at
		FROM approval_rules
	`)
}

func migrateApprovalRulesOrigins(db *sqlx.DB) error {
	return migrateApprovalRulesReplaceTable(db, `
		CREATE TABLE approval_rules_migration_tmp (
			session_id string NOT NULL,
			scope_kind string NOT NULL DEFAULT '',
			scope_value string NOT NULL DEFAULT '',
			rule_type string NOT NULL,
			tool_name string NOT NULL,
			pattern string NOT NULL DEFAULT '',
			paths string NOT NULL DEFAULT '',
			origins string NOT NULL DEFAULT '',
			mode string NOT NULL DEFAULT '',
			created_at datetime NOT NULL DEFAULT (strftime ('%Y-%m-%d %H:%M:%f', 'now')),
			PRIMARY KEY (session_id, scope_kind, scope_value, rule_type, tool_name, pattern, paths, origins, mode),
			FOREIGN KEY (session_id) REFERENCES sessions (id) ON DELETE CASCADE
		)
	`, `
		INSERT INTO approval_rules_migration_tmp
			(session_id, scope_kind, scope_value, rule_type, tool_name, pattern, paths, origins, mode, created_at)
		SELECT session_id, scope_kind, scope_value, rule_type, tool_name, pattern, paths, '', mode, created_at
		FROM approval_rules
	`)
}

// migrateApprovalRulesReplaceTable rebuilds the approval_rules table by
// creating a temporary table from newTableDDL, copying rows via
// insertSelect, dropping the original, and renaming the temp table into
// its place. SQLite cannot ALTER the PRIMARY KEY in place, so any
// migration that changes the key shape must go through this path.
//
// The temporary table is always named approval_rules_migration_tmp so
// callers do not have to invent unique names per migration.
func migrateApprovalRulesReplaceTable(db *sqlx.DB, newTableDDL, insertSelect string) error {
	tx, err := db.Beginx()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	for _, q := range []string{
		newTableDDL,
		insertSelect,
		`DROP TABLE approval_rules`,
		`ALTER TABLE approval_rules_migration_tmp RENAME TO approval_rules`,
	} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	return tx.Commit()
}

type DB struct {
	db *sqlx.DB
}

// Session in the database.
type Session struct {
	ID        string    `db:"id"`
	Title     string    `db:"title"`
	UpdatedAt time.Time `db:"updated_at"`
	API       *string   `db:"api"`
	Model     *string   `db:"model"`
}

func (c *DB) Close() error {
	return c.db.Close() //nolint: wrapcheck
}

func (c *DB) Save(id, title, api, model string) error {
	return c.saveMetadata(c.db, id, title, api, model)
}

type sqlExecutor interface {
	Exec(query string, args ...any) (sql.Result, error)
	Rebind(query string) string
}

func (c *DB) saveMetadata(exec sqlExecutor, id, title, api, model string) error {
	res, err := exec.Exec(exec.Rebind(`
		UPDATE sessions
		SET
		  title = ?,
		  api = ?,
		  model = ?,
		  updated_at = CURRENT_TIMESTAMP
		WHERE
		  id = ?
	`), title, api, model, id)
	if err != nil {
		return fmt.Errorf("Save: %w", err)
	}

	rows, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("Save: %w", err)
	}

	if rows > 0 {
		return nil
	}

	if _, err := exec.Exec(exec.Rebind(`
		INSERT INTO
		  sessions (id, title, api, model)
		VALUES
		  (?, ?, ?, ?)
	`), id, title, api, model); err != nil {
		return fmt.Errorf("Save: %w", err)
	}

	return nil
}

func (c *DB) SaveSession(
	id, title, api, model string,
	messages []proto.Message,
	rules []approval.Rule,
	summaries ...*ContextSummary,
) error {
	compactedMsgs, blobs := externalizeSessionBlobs(messages)
	encoded, err := encodeSession(compactedMsgs)
	if err != nil {
		return err
	}
	tx, err := c.db.Beginx()
	if err != nil {
		return fmt.Errorf("SaveSession: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := c.saveMetadata(tx, id, title, api, model); err != nil {
		return err
	}
	if _, err := tx.Exec(tx.Rebind(`
		INSERT INTO session_messages (session_id, messages)
		VALUES (?, ?)
		ON CONFLICT(session_id) DO UPDATE SET messages = excluded.messages
	`), id, encoded); err != nil {
		return fmt.Errorf("SaveSession messages: %w", err)
	}
	if _, err := tx.Exec(`DELETE FROM session_blob_refs WHERE session_id = ?`, id); err != nil {
		return fmt.Errorf("SaveSession blob refs: %w", err)
	}
	for hash, data := range blobs {
		var exists int
		if err := tx.Get(&exists, `SELECT count(*) FROM session_blobs WHERE sha256 = ?`, hash); err != nil {
			return fmt.Errorf("SaveSession check blob: %w", err)
		}
		if exists == 0 {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO session_blobs (sha256, data) VALUES (?, ?)`, hash, data); err != nil {
				return fmt.Errorf("SaveSession blob: %w", err)
			}
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO session_blob_refs (session_id, sha256) VALUES (?, ?)`, id, hash); err != nil {
			return fmt.Errorf("SaveSession blob ref: %w", err)
		}
	}
	if _, err := tx.Exec(tx.Rebind(`
		DELETE FROM approval_rules WHERE session_id = ?
	`), id); err != nil {
		return fmt.Errorf("SaveSession rules: %w", err)
	}
	for _, rule := range approval.Dedupe(rules) {
		paths, err := json.Marshal(rule.Paths)
		if err != nil {
			return fmt.Errorf("SaveSession paths: %w", err)
		}
		origins, err := json.Marshal(rule.Origins)
		if err != nil {
			return fmt.Errorf("SaveSession origins: %w", err)
		}
		if _, err := tx.Exec(tx.Rebind(`
			INSERT INTO approval_rules (session_id, scope_kind, scope_value, rule_type, tool_name, pattern, paths, origins, mode)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		`), id, rule.ScopeKind, rule.ScopeValue, rule.Type, rule.Tool, rule.Pattern, string(paths), string(origins), string(rule.Mode)); err != nil {
			return fmt.Errorf("SaveSession rule: %w", err)
		}
	}
	if _, err := tx.Exec(`DELETE FROM context_summaries WHERE session_id = ?`, id); err != nil {
		return err
	}
	if len(summaries) > 0 && summaries[0] != nil {
		summary := summaries[0]
		if !summary.Matches(messages) {
			return fmt.Errorf("context summary does not match the saved transcript")
		}
		data, err := json.Marshal(summary)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO context_summaries(session_id, snapshot) VALUES (?, ?)`, id, data); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("SaveSession commit: %w", err)
	}
	return nil
}

func (c *DB) ReadMessages(id string, messages *[]proto.Message) error {
	var encoded []byte
	if err := c.db.Get(&encoded, c.db.Rebind(`
		SELECT messages FROM session_messages WHERE session_id = ?
	`), id); err != nil {
		return fmt.Errorf("ReadMessages: %w", err)
	}
	if err := decodeSessionBytes(encoded, messages); err != nil {
		return fmt.Errorf("ReadMessages: %w", err)
	}
	if err := c.hydrateSessionBlobs(*messages); err != nil {
		return fmt.Errorf("ReadMessages: %w", err)
	}
	return nil
}

func externalizeSessionBlobs(messages []proto.Message) ([]proto.Message, map[string][]byte) {
	hasLarge := false
	for _, msg := range messages {
		for _, a := range msg.Media {
			if len(a.Data) >= sessionBlobThreshold {
				hasLarge = true
				break
			}
		}
		if hasLarge {
			break
		}
		for _, img := range msg.Images {
			if len(img.Data) >= sessionBlobThreshold {
				hasLarge = true
				break
			}
		}
		if hasLarge {
			break
		}
	}
	if !hasLarge {
		return messages, nil
	}
	out := make([]proto.Message, len(messages))
	blobs := map[string][]byte{}
	ref := func(data []byte) []byte {
		sum := sha256.Sum256(data)
		hash := hex.EncodeToString(sum[:])
		if _, ok := blobs[hash]; !ok {
			blobs[hash] = data
		}
		return []byte(sessionBlobPrefix + hash)
	}
	for i, msg := range messages {
		out[i] = msg
		if len(msg.Media) > 0 {
			media := make([]proto.MediaAttachment, len(msg.Media))
			copy(media, msg.Media)
			for j := range media {
				if len(media[j].Data) >= sessionBlobThreshold {
					media[j].Data = ref(media[j].Data)
				}
			}
			out[i].Media = media
		}
		if len(msg.Images) > 0 {
			imgs := make([]proto.Image, len(msg.Images))
			copy(imgs, msg.Images)
			for j := range imgs {
				if len(imgs[j].Data) >= sessionBlobThreshold {
					imgs[j].Data = ref(imgs[j].Data)
				}
			}
			out[i].Images = imgs
		}
	}
	return out, blobs
}

func (c *DB) hydrateSessionBlobs(messages []proto.Message) error {
	prefix := []byte(sessionBlobPrefix)
	cache := map[string][]byte{}
	load := func(data []byte) ([]byte, error) {
		if len(data) != len(prefix)+64 || !bytes.HasPrefix(data, prefix) {
			return data, nil
		}
		hash := string(data[len(prefix):])
		if cached, ok := cache[hash]; ok {
			return append([]byte(nil), cached...), nil
		}
		var blob []byte
		if err := c.db.Get(&blob, `SELECT data FROM session_blobs WHERE sha256 = ?`, hash); err != nil {
			return nil, fmt.Errorf("read session blob %s: %w", hash[:min(12, len(hash))], err)
		}
		cache[hash] = blob
		return append([]byte(nil), blob...), nil
	}
	for i := range messages {
		for j := range messages[i].Media {
			loaded, err := load(messages[i].Media[j].Data)
			if err != nil {
				return err
			}
			messages[i].Media[j].Data = loaded
		}
		for j := range messages[i].Images {
			loaded, err := load(messages[i].Images[j].Data)
			if err != nil {
				return err
			}
			messages[i].Images[j].Data = loaded
		}
	}
	return nil
}

type ruleRow struct {
	ScopeKind  string `db:"scope_kind"`
	ScopeValue string `db:"scope_value"`
	Type       string `db:"rule_type"`
	Tool       string `db:"tool_name"`
	Pattern    string `db:"pattern"`
	Paths      string `db:"paths"`
	Origins    string `db:"origins"`
	Mode       string `db:"mode"`
}

func (c *DB) ApprovalRules(id string) ([]approval.Rule, error) {
	var rows []ruleRow
	if id == "" {
		return nil, nil
	}
	if err := c.db.Select(&rows, c.db.Rebind(`
		SELECT scope_kind, scope_value, rule_type, tool_name, pattern, paths, origins, mode
		FROM approval_rules
		WHERE session_id = ?
		ORDER BY created_at, scope_kind, scope_value, rule_type, tool_name, pattern, paths, origins, mode
	`), id); err != nil {
		return nil, fmt.Errorf("ApprovalRules: %w", err)
	}
	rules := make([]approval.Rule, 0, len(rows))
	for _, row := range rows {
		// Normalize the old serialized directory context on read. New rules
		// use the current discriminator; legacy modes remain unchanged.
		if row.ScopeKind == "workspace" {
			row.ScopeKind = string(approval.ScopeWorkingDir)
		}
		rule := approval.Rule{
			ScopeKind:  approval.ScopeKind(row.ScopeKind),
			ScopeValue: row.ScopeValue,
			Type:       approval.RuleType(row.Type),
			Tool:       row.Tool,
			Pattern:    row.Pattern,
			Mode:       approval.AccessClass(row.Mode),
		}
		if row.Paths != "" && row.Paths != "null" {
			if err := json.Unmarshal([]byte(row.Paths), &rule.Paths); err != nil {
				return nil, fmt.Errorf("ApprovalRules: decode paths for %s/%s: %w", row.Type, row.Tool, err)
			}
		}
		if row.Origins != "" && row.Origins != "null" {
			if err := json.Unmarshal([]byte(row.Origins), &rule.Origins); err != nil {
				return nil, fmt.Errorf("ApprovalRules: decode origins for %s/%s: %w", row.Type, row.Tool, err)
			}
		}
		rules = append(rules, rule)
	}
	return rules, nil
}

func (c *DB) Delete(id string) error {
	tx, err := c.db.Beginx()
	if err != nil {
		return fmt.Errorf("Delete: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(tx.Rebind(`
		DELETE FROM approval_rules WHERE session_id = ?
	`), id); err != nil {
		return fmt.Errorf("Delete rules: %w", err)
	}
	if _, err := tx.Exec(tx.Rebind(`
		DELETE FROM session_messages WHERE session_id = ?
	`), id); err != nil {
		return fmt.Errorf("Delete messages: %w", err)
	}
	if _, err := tx.Exec(tx.Rebind(`
		DELETE FROM sessions
		WHERE
		  id = ?
	`), id); err != nil {
		return fmt.Errorf("Delete: %w", err)
	}
	if _, err := tx.Exec(`
		DELETE FROM session_blobs
		WHERE sha256 NOT IN (SELECT sha256 FROM session_blob_refs)
	`); err != nil {
		return fmt.Errorf("Delete orphan blobs: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("Delete commit: %w", err)
	}
	return nil
}

func (c *DB) MigrateLegacySessions(sessionDir string) error {
	dir := filepath.Join(filepath.Dir(sessionDir), "conversations")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("read legacy sessions: %w", err)
	}
	var migrationErrors []error
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".gob" {
			continue
		}
		id := strings.TrimSuffix(entry.Name(), ".gob")
		path := filepath.Join(dir, entry.Name())
		if !IDPattern.MatchString(id) {
			migrationErrors = append(migrationErrors,
				fmt.Errorf("legacy session %s has an invalid ID; file retained", path))
			continue
		}
		var exists int
		if err := c.db.Get(&exists, c.db.Rebind(`
			SELECT count(*) FROM sessions WHERE id = ?
		`), id); err != nil {
			migrationErrors = append(migrationErrors, fmt.Errorf("check legacy session %s: %w", id, err))
			continue
		}
		if exists == 0 {
			migrationErrors = append(migrationErrors,
				fmt.Errorf("legacy session %s has no database metadata; file retained", id))
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			migrationErrors = append(migrationErrors, fmt.Errorf("read legacy session %s: %w", id, err))
			continue
		}
		var messages []proto.Message
		if err := decodeSessionBytes(data, &messages); err != nil {
			migrationErrors = append(migrationErrors,
				fmt.Errorf("decode legacy session %s: %w; file retained", id, err))
			continue
		}
		encoded, err := encodeSession(messages)
		if err != nil {
			migrationErrors = append(migrationErrors, fmt.Errorf("encode legacy session %s: %w", id, err))
			continue
		}
		var existing []byte
		existingErr := c.db.Get(&existing, c.db.Rebind(`
			SELECT messages FROM session_messages WHERE session_id = ?
		`), id)
		if existingErr == nil {
			var existingMessages []proto.Message
			if err := decodeSessionBytes(existing, &existingMessages); err == nil {
				if err := os.Remove(path); err != nil {
					migrationErrors = append(migrationErrors,
						fmt.Errorf("remove migrated legacy session %s: %w", id, err))
				}
				continue
			}
		} else if !errors.Is(existingErr, sql.ErrNoRows) {
			migrationErrors = append(migrationErrors,
				fmt.Errorf("check migrated session %s: %w", id, existingErr))
			continue
		}
		if err := c.migrateOneLegacySession(id, encoded); err != nil {
			migrationErrors = append(migrationErrors, fmt.Errorf("migrate legacy session %s: %w", id, err))
			continue
		}
		if err := os.Remove(path); err != nil {
			migrationErrors = append(migrationErrors,
				fmt.Errorf("remove migrated legacy session %s: %w", id, err))
		}
	}
	return errors.Join(migrationErrors...)
}

// migrateOneLegacySession persists a single legacy session in
// its own transaction. The defer-Rollback pattern mirrors the other
// migration helpers in this file (migrateApprovalRulesScope,
// migrateApprovalRulesPaths, SaveSession, Delete): a Rollback on an
// already-committed transaction is a documented no-op, so this is safe
// to call unconditionally and guarantees the transaction handle is
// released even if Commit fails.
func (c *DB) migrateOneLegacySession(id string, encoded []byte) error {
	tx, err := c.db.Beginx()
	if err != nil {
		return fmt.Errorf("begin legacy migration: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(tx.Rebind(`
		INSERT INTO session_messages (session_id, messages)
		VALUES (?, ?)
		ON CONFLICT(session_id) DO UPDATE SET messages = excluded.messages
	`), id, encoded); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit legacy session: %w", err)
	}
	return nil
}

func (c *DB) ListOlderThan(t time.Duration) ([]Session, error) {
	var sessions []Session
	if err := c.db.Select(&sessions, c.db.Rebind(`
		SELECT
		  *
		FROM
		  sessions
		WHERE
		  updated_at < ?
		`), time.Now().Add(-t)); err != nil {
		return nil, fmt.Errorf("ListOlderThan: %w", err)
	}
	return sessions, nil
}

func (c *DB) FindHEAD() (*Session, error) {
	var session Session
	if err := c.db.Get(&session, `
		SELECT
		  *
		FROM
		  sessions
		ORDER BY
		  updated_at DESC
		LIMIT
		  1
	`); err != nil {
		return nil, fmt.Errorf("FindHead: %w", err)
	}
	return &session, nil
}

func (c *DB) findByExactTitle(result *[]Session, in string) error {
	if err := c.db.Select(result, c.db.Rebind(`
		SELECT
		  *
		FROM
		  sessions
		WHERE
		  title = ?
	`), in); err != nil {
		return fmt.Errorf("findByExactTitle: %w", err)
	}
	return nil
}

func escapeSQLiteGlob(s string) string {
	var sb strings.Builder
	sb.Grow(len(s))
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '*', '?', '[':
			sb.WriteByte('[')
			sb.WriteByte(s[i])
			sb.WriteByte(']')
		default:
			sb.WriteByte(s[i])
		}
	}
	return sb.String()
}

func (c *DB) findByIDOrTitle(result *[]Session, in string) error {
	if err := c.db.Select(result, c.db.Rebind(`
		SELECT
		  *
		FROM
		  sessions
		WHERE
		  substr(id, 1, length(?)) = ?
		  OR title = ?
	`), in, in, in); err != nil {
		return fmt.Errorf("findByIDOrTitle: %w", err)
	}
	return nil
}

func (c *DB) Completions(in string) ([]string, error) {
	var result []string
	escapedTitle := escapeSQLiteGlob(in) + "*"
	if err := c.db.Select(&result, c.db.Rebind(`
		SELECT
		  printf (
		    '%s%c%s',
		    CASE
		      WHEN length (?) < ? THEN substr (id, 1, ?)
		      ELSE id
		    END,
		    char(9),
		    title
		  )
		FROM
		  sessions
		WHERE
		  substr(id, 1, length(?)) = ?
		UNION
		SELECT
		  printf ("%s%c%s", title, char(9), substr (id, 1, ?))
		FROM
		  sessions
		WHERE
		  title glob ?
	`), in, ShortIDLength, ShortIDLength, in, in, ShortIDLength, escapedTitle); err != nil {
		return result, fmt.Errorf("Completions: %w", err)
	}
	return result, nil
}

func (c *DB) Find(in string) (*Session, error) {
	var sessions []Session
	var err error

	if len(in) < MinIDLength {
		err = c.findByExactTitle(&sessions, in)
	} else {
		err = c.findByIDOrTitle(&sessions, in)
	}
	if err != nil {
		return nil, fmt.Errorf("Find %q: %w", in, err)
	}

	if len(sessions) > 1 {
		return nil, fmt.Errorf("%w: %s", ErrManyMatches, in)
	}
	if len(sessions) == 1 {
		return &sessions[0], nil
	}
	return nil, fmt.Errorf("%w: %s", ErrNoMatches, in)
}

func (c *DB) List() ([]Session, error) {
	var sessions []Session
	if err := c.db.Select(&sessions, `
		SELECT
		  *
		FROM
		  sessions
		ORDER BY
		  updated_at DESC
	`); err != nil {
		return sessions, fmt.Errorf("List: %w", err)
	}
	return sessions, nil
}

func (c *DB) HasSessions() (bool, error) {
	var count int
	if err := c.db.Get(&count, `
		SELECT count(*)
		FROM sessions
	`); err != nil {
		return false, fmt.Errorf("HasSessions: %w", err)
	}
	return count > 0, nil
}
