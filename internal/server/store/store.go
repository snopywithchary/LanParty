// Package store persists server identity, groups, members and accepted messages.
// The caller authenticates the sender and authorizes the group, role and files.
package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	_ "modernc.org/sqlite"
)

type Store struct {
	db            *gorm.DB
	files         string
	seal          cipher.AEAD
	serverID      string
	objectKey     []byte
	legacyObjects bool
}

type schemaVersion struct {
	Version  int    `gorm:"primaryKey;autoIncrement:false"`
	KeyCheck []byte `gorm:"not null"`
}

// A message is its own immutable receipt. Only imported messages may lack
// a request ID. NULL keeps those rows outside the deduplication constraint.
type messageRow struct {
	GroupID      string  `gorm:"primaryKey;uniqueIndex:by_id;uniqueIndex:by_request;uniqueIndex:by_legacy_cursor"`
	Seq          int64   `gorm:"primaryKey;autoIncrement:false"`
	ID           string  `gorm:"not null;uniqueIndex:by_id"`
	MemberID     string  `gorm:"not null;uniqueIndex:by_request"`
	Role         string  `gorm:"not null;uniqueIndex:by_request"`
	RequestID    *string `gorm:"uniqueIndex:by_request"`
	LegacyCursor *int64  `gorm:"uniqueIndex:by_legacy_cursor"`
	Payload      []byte  `gorm:"not null"`
}

func Open(dir string, key []byte) (*Store, error) {
	return openStore(dir, key, false)
}

// OpenSnapshot keeps the attachment layout of a v4 backup intact. Its
// manifest and source files must be audited before any consolidation.
func OpenSnapshot(dir string, key []byte) (*Store, error) {
	return openStore(dir, key, true)
}

func openStore(dir string, key []byte, snapshot bool) (*Store, error) {
	if len(key) != 32 {
		return nil, errors.New("expected a 32-byte store key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	objectKey, err := hkdf.Key(sha256.New, key, nil, "tongpin/object-index/v1", 32)
	if err != nil {
		return nil, err
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	files := filepath.Join(root, "files")
	if err = os.MkdirAll(files, 0700); err != nil {
		return nil, err
	}
	// Set connection-scoped options on every new connection. BEGIN IMMEDIATE
	// serializes sequence allocation with the receipt lookup, including after reopen.
	// Durable commits on the Windows temporary volume can keep a second
	// writer waiting for over 5 seconds. Let SQLite wait for the lock
	// without resubmitting a transaction whose commit result is unknown.
	dsn := filepath.Join(root, "tongpin.db") + "?_txlock=immediate&_pragma=busy_timeout(15000)" +
		"&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)"
	pool, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	pool.SetMaxOpenConns(1)
	db, err := gorm.Open(sqlite.Dialector{Conn: pool}, &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		pool.Close()
		return nil, err
	}
	s := &Store{db: db, files: files, seal: aead, objectKey: objectKey}
	if err = db.Transaction(func(tx *gorm.DB) error {
		if err := s.initialize(tx); err != nil {
			return err
		}
		return s.initObjects(tx, snapshot)
	}); err != nil {
		pool.Close()
		return nil, err
	}
	if !snapshot {
		if err := s.cleanRetiredObjects(); err != nil {
			pool.Close()
			return nil, fmt.Errorf("清理已合并的旧附件失败: %w", err)
		}
	}
	return s, nil
}

func (s *Store) initialize(tx *gorm.DB) error {
	if err := s.initChat(tx); err != nil {
		return err
	}
	if err := s.initArchive(tx); err != nil {
		return err
	}
	if err := s.initDiscussions(tx); err != nil {
		return err
	}
	return s.initMigration(tx)
}

func (s *Store) initChat(tx *gorm.DB) error {
	m := tx.Migrator()
	if !m.HasTable(&schemaVersion{}) {
		if err := m.CreateTable(&schemaVersion{}, &messageRow{}); err != nil {
			return err
		}
		return s.initGroups(tx)
	}
	var schema schemaVersion
	if err := tx.Order("version DESC").Take(&schema).Error; err != nil {
		return err
	}
	if schema.Version < 1 || schema.Version > 5 {
		return fmt.Errorf("unsupported schema version %d", schema.Version)
	}
	label := []byte(fmt.Sprintf("tongpin/schema/%d", schema.Version))
	id, err := s.seal.Open(nil, nil, schema.KeyCheck, label)
	if err != nil {
		return errors.New("invalid database key or damaged header")
	}
	if !m.HasTable(&messageRow{}) {
		return errors.New("missing message table")
	}
	if schema.Version == 1 {
		return s.initGroups(tx)
	}
	if len(id) == 0 || !m.HasTable(&groupRow{}) || !m.HasTable(&membership{}) {
		return errors.New("incomplete group schema")
	}
	s.serverID = string(id)
	return nil
}

// The v2 key check also authenticates the instance ID. Restoring this database
// preserves its identity regardless of its path or listening address.
func (s *Store) initGroups(tx *gorm.DB) error {
	if err := tx.Migrator().CreateTable(&groupRow{}, &membership{}); err != nil {
		return err
	}
	s.serverID = rand.Text()
	check := s.seal.Seal(nil, nil, []byte(s.serverID), []byte("tongpin/schema/2"))
	return tx.Create(&schemaVersion{Version: 2, KeyCheck: check}).Error
}

func (s *Store) ServerID() string { return s.serverID }

func (s *Store) Close() error {
	pool, err := s.db.DB()
	if err != nil {
		return err
	}
	return pool.Close()
}
