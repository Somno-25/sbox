package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/sbox-panel/sbox-panel/internal/model"
)

// ErrNotFound is returned when a requested database record does not exist.
var ErrNotFound = errors.New("record not found")

// ErrDBClosed is returned when the database is temporarily closed (e.g. during live restore).
var ErrDBClosed = errors.New("database is temporarily closed")

// TrafficDeltaInput represents an incremental traffic delta for a member/inbound pair.
type TrafficDeltaInput struct {
	InboundTag string
	MemberName string
	Upload     int64
	Download   int64
}

// Store wraps the SQLite database connection and provides domain CRUD operations.
type Store struct {
	mu      sync.RWMutex
	writeMu sync.Mutex
	db      *sql.DB
	path    string
}

func openSQLiteDB(dbPath string) (*sql.DB, error) {
	if dbPath != ":memory:" && !strings.HasPrefix(dbPath, "file:") {
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
			return nil, fmt.Errorf("create db parent dir: %w", err)
		}
	}

	dsn := dbPath
	if dbPath != ":memory:" && !strings.Contains(dbPath, "?") {
		dsn = dbPath + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)&_pragma=synchronous(NORMAL)"
	}

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}

	// File-backed WAL databases support concurrent readers while writes serialize via busy_timeout + writeMu.
	// In-memory databases must keep a single connection so all queries share the same in-memory instance.
	if dbPath == ":memory:" {
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(1)
	} else {
		db.SetMaxOpenConns(8)
		db.SetMaxIdleConns(4)
	}
	db.SetConnMaxLifetime(0)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}
	if dbPath != ":memory:" && !strings.HasPrefix(dbPath, "file:") {
		for _, f := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
			_ = os.Chmod(f, 0o600)
		}
	}

	pragmas := []string{
		"PRAGMA foreign_keys = ON;",
		"PRAGMA busy_timeout = 5000;",
		"PRAGMA synchronous = NORMAL;",
	}
	if dbPath != ":memory:" {
		pragmas = append([]string{"PRAGMA journal_mode = WAL;"}, pragmas...)
	}
	for _, p := range pragmas {
		if _, err := db.ExecContext(ctx, p); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("exec %s: %w", p, err)
		}
	}
	return db, nil
}

// Open opens or creates the SQLite database at dbPath, enables WAL mode, and runs all migrations.
func Open(dbPath string) (*Store, error) {
	db, err := openSQLiteDB(dbPath)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	s := &Store{db: db, path: dbPath}
	if err := s.Migrate(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("run migrations: %w", err)
	}
	return s, nil
}

// Close closes the underlying database handle.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	err := s.db.Close()
	s.db = nil
	return err
}

// Reopen closes the current SQLite handle (if open), reopens it, and runs migrations.
func (s *Store) Reopen(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		_, _ = s.db.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE);")
		_ = s.db.Close()
		s.db = nil
	}
	db, err := openSQLiteDB(s.path)
	if err != nil {
		return err
	}
	s.db = db
	return s.Migrate(ctx)
}

// CheckpointWAL flushes pending WAL pages to the main database file (best-effort before online snapshot).
func (s *Store) CheckpointWAL(ctx context.Context) error {
	s.mu.RLock()
	db := s.db
	s.mu.RUnlock()
	if db == nil {
		return errors.New("database is closed")
	}
	_, err := db.ExecContext(ctx, "PRAGMA wal_checkpoint(PASSIVE);")
	return err
}

// WithClosedDB checkpoints WAL, closes the SQLite handle exclusively, invokes fn(dbPath) (e.g. backup.RestoreArchive),
// and ALWAYS reopens SQLite and runs migrations before returning so the panel remains operational even on restore error.
func (s *Store) WithClosedDB(ctx context.Context, fn func(dbPath string) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.path == "" || s.path == ":memory:" || strings.HasPrefix(s.path, "file:") {
		return errors.New("cannot replace an in-memory database")
	}

	if s.db != nil {
		_, _ = s.db.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE);")
		_ = s.db.Close()
		s.db = nil
	}

	fnErr := fn(s.path)

	db, openErr := openSQLiteDB(s.path)
	if openErr != nil {
		if fnErr != nil {
			return fmt.Errorf("%w (reopen failed: %v)", fnErr, openErr)
		}
		return fmt.Errorf("reopen database after restore: %w", openErr)
	}
	s.db = db

	if migErr := s.Migrate(ctx); migErr != nil {
		if fnErr != nil {
			return fmt.Errorf("%w (migrate failed: %v)", fnErr, migErr)
		}
		return fmt.Errorf("migrate database after restore: %w", migErr)
	}
	return fnErr
}

// DB exposes the underlying *sql.DB handle.
func (s *Store) DB() *sql.DB {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.db
}

// Path returns the configured database path.
func (s *Store) Path() string {
	return s.path
}

// Migrate applies all pending SQLite schema migrations idempotently, including Milestone 3, 4, and 5 upgrades.
func (s *Store) Migrate(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version INTEGER PRIMARY KEY,
			name TEXT NOT NULL,
			applied_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
		);
	`)
	if err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}

	for _, m := range model.Migrations {
		var exists int
		err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM schema_migrations WHERE version = ?`, m.Version).Scan(&exists)
		if err != nil {
			return fmt.Errorf("check migration %d: %w", m.Version, err)
		}
		if exists > 0 {
			continue
		}

		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin migration %d: %w", m.Version, err)
		}
		if _, err := tx.ExecContext(ctx, m.SQL); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("exec migration %d (%s): %w", m.Version, m.Name, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, name) VALUES (?, ?)`, m.Version, m.Name); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("record migration %d: %w", m.Version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration %d: %w", m.Version, err)
		}
	}

	if err := s.ensureMilestone3Schema(ctx); err != nil {
		return err
	}
	if err := s.ensureMilestone4Schema(ctx); err != nil {
		return err
	}
	return s.ensureMilestone5Schema(ctx)
}

// TableNames returns all user table names in SQLite (excluding sqlite_* internal tables).
func (s *Store) TableNames(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

// --- Settings CRUD ---

func (s *Store) GetSetting(ctx context.Context, key string) (string, bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil {
		return "", false, ErrDBClosed
	}
	var value string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return value, true, nil
}

func (s *Store) GetSettingDefault(ctx context.Context, key, def string) (string, error) {
	val, ok, err := s.GetSetting(ctx, key)
	if err != nil {
		return "", err
	}
	if !ok {
		return def, nil
	}
	return val, nil
}

func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO settings (key, value, updated_at)
		VALUES (?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = CURRENT_TIMESTAMP
	`, key, value)
	return err
}

func (s *Store) SetSettings(ctx context.Context, kv map[string]string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO settings (key, value, updated_at)
		VALUES (?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = CURRENT_TIMESTAMP
	`)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	defer stmt.Close()

	for k, v := range kv {
		if _, err := stmt.ExecContext(ctx, k, v); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) DeleteSetting(ctx context.Context, key string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, key)
	return err
}

func getAllSettingsFromDB(ctx context.Context, db *sql.DB) (map[string]string, error) {
	if db == nil {
		return nil, ErrDBClosed
	}
	rows, err := db.QueryContext(ctx, `SELECT key, value FROM settings`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := make(map[string]string)
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}

func (s *Store) GetAllSettings(ctx context.Context) (map[string]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return getAllSettingsFromDB(ctx, s.db)
}

// NormalizeBasePath ensures a base path starts with "/" and has no trailing "/" (unless empty or "/").
func NormalizeBasePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	for strings.Contains(p, "//") {
		p = strings.ReplaceAll(p, "//", "/")
	}
	if len(p) > 1 {
		p = strings.TrimRight(p, "/")
	}
	return p
}

// RandomHex generates n random bytes encoded as lowercase hex.
func RandomHex(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// EnsureBootstrapDefaults populates essential first-boot settings (random secret Web Base Path,
// JWT secret, instance ID, listen port, log level) if not already present.
func (s *Store) EnsureBootstrapDefaults(ctx context.Context, defaultPort int) (basePath, instanceID, jwtSecret string, err error) {
	if defaultPort <= 0 {
		defaultPort = 18080
	}

	all, err := s.GetAllSettings(ctx)
	if err != nil {
		return "", "", "", err
	}

	toWrite := make(map[string]string)

	basePath = NormalizeBasePath(all[model.SettingWebBasePath])
	if basePath == "" || basePath == "/" {
		suffix, err := RandomHex(4)
		if err != nil {
			return "", "", "", fmt.Errorf("generate random base path: %w", err)
		}
		basePath = "/sbox-" + suffix
		toWrite[model.SettingWebBasePath] = basePath
	}

	instanceID = strings.TrimSpace(all[model.SettingInstanceID])
	if instanceID == "" {
		suffix, err := RandomHex(3)
		if err != nil {
			return "", "", "", fmt.Errorf("generate instance id: %w", err)
		}
		host, _ := os.Hostname()
		host = sanitizeInstanceSegment(host)
		if host != "" {
			instanceID = fmt.Sprintf("%s-%s", host, suffix)
		} else {
			instanceID = "sbox-" + suffix
		}
		toWrite[model.SettingInstanceID] = instanceID
	}

	jwtSecret = strings.TrimSpace(all[model.SettingJWTSecret])
	if jwtSecret == "" {
		jwtSecret, err = RandomHex(32)
		if err != nil {
			return "", "", "", fmt.Errorf("generate jwt secret: %w", err)
		}
		toWrite[model.SettingJWTSecret] = jwtSecret
	}

	if _, ok := all[model.SettingListenPort]; !ok {
		toWrite[model.SettingListenPort] = strconv.Itoa(defaultPort)
	}
	if _, ok := all[model.SettingLogLevel]; !ok {
		toWrite[model.SettingLogLevel] = "info"
	}
	if _, ok := all[model.SettingInitialized]; !ok {
		toWrite[model.SettingInitialized] = "false"
	}
	if _, ok := all[model.SettingTOTPEnabled]; !ok {
		toWrite[model.SettingTOTPEnabled] = "false"
	}
	if _, ok := all[model.SettingPanelTLSCertID]; !ok {
		toWrite[model.SettingPanelTLSCertID] = "0"
	}

	if len(toWrite) > 0 {
		if err := s.SetSettings(ctx, toWrite); err != nil {
			return "", "", "", err
		}
	}

	// Keep local master node (id=1) name aligned with bootstrapped instance_id on fresh DBs.
	_, _ = s.db.ExecContext(ctx, `
		UPDATE nodes SET name = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = 1 AND (name = '' OR name = 'local-master')
	`, instanceID)

	return basePath, instanceID, jwtSecret, nil
}

func sanitizeInstanceSegment(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		} else if r == '_' || r == '.' || r == ' ' {
			b.WriteByte('-')
		}
		if b.Len() >= 20 {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

// GetPanelSettings aggregates public panel settings from the key-value settings table.
func (s *Store) GetPanelSettings(ctx context.Context) (model.PanelSettings, error) {
	all, err := s.GetAllSettings(ctx)
	if err != nil {
		return model.PanelSettings{}, err
	}
	port, _ := strconv.Atoi(all[model.SettingListenPort])
	if port <= 0 {
		port = 18080
	}
	panelCertID, _ := strconv.ParseInt(all[model.SettingPanelTLSCertID], 10, 64)
	if panelCertID < 0 {
		panelCertID = 0
	}
	logLevel := all[model.SettingLogLevel]
	if logLevel == "" {
		logLevel = "info"
	}
	return model.PanelSettings{
		InstanceID:       all[model.SettingInstanceID],
		WebBasePath:      NormalizeBasePath(all[model.SettingWebBasePath]),
		ListenPort:       port,
		PublicIPv4:       all[model.SettingPublicIPv4],
		PublicIPv6:       all[model.SettingPublicIPv6],
		GithubProxy:      all[model.SettingGithubProxy],
		LogLevel:         logLevel,
		TOTPEnabled:      all[model.SettingTOTPEnabled] == "true",
		PanelCertID:      panelCertID,
		PublicSubEnabled: all[model.SettingPublicSubEnabled] != "false",
	}, nil
}

// UpdatePanelSettings persists editable PanelSettings fields atomically and keeps local node id=1 in sync.
func (s *Store) UpdatePanelSettings(ctx context.Context, ps model.PanelSettings) error {
	updates := map[string]string{
		model.SettingPublicIPv4:     strings.TrimSpace(ps.PublicIPv4),
		model.SettingPublicIPv6:     strings.TrimSpace(ps.PublicIPv6),
		model.SettingGithubProxy:    strings.TrimSpace(ps.GithubProxy),
		model.SettingPanelTLSCertID: strconv.FormatInt(maxInt64(ps.PanelCertID, 0), 10),
	}
	if id := strings.TrimSpace(ps.InstanceID); id != "" {
		updates[model.SettingInstanceID] = id
	}
	if bp := NormalizeBasePath(ps.WebBasePath); bp != "" && bp != "/" {
		updates[model.SettingWebBasePath] = bp
	}
	if ps.ListenPort > 0 && ps.ListenPort <= 65535 {
		updates[model.SettingListenPort] = strconv.Itoa(ps.ListenPort)
	}
	if ll := strings.TrimSpace(ps.LogLevel); ll != "" {
		updates[model.SettingLogLevel] = ll
	}
	if err := s.SetSettings(ctx, updates); err != nil {
		return err
	}

	// Keep local node id=1 synced with panel-level settings.
	if local, err := s.GetNode(ctx, 1); err == nil {
		if id := strings.TrimSpace(ps.InstanceID); id != "" {
			local.Name = id
		}
		local.PublicIPv4 = strings.TrimSpace(ps.PublicIPv4)
		local.PublicIPv6 = strings.TrimSpace(ps.PublicIPv6)
		local.GithubProxy = strings.TrimSpace(ps.GithubProxy)
		if ll := strings.TrimSpace(ps.LogLevel); ll != "" {
			local.LogLevel = ll
		}
		_ = s.UpdateNode(ctx, local)
	}
	return nil
}

// --- Certificates CRUD ---

func marshalDomains(domains []string) (primary string, raw string) {
	cleaned := make([]string, 0, len(domains))
	for _, d := range domains {
		d = strings.TrimSpace(d)
		if d != "" {
			cleaned = append(cleaned, d)
		}
	}
	if len(cleaned) > 0 {
		primary = cleaned[0]
	}
	b, _ := json.Marshal(cleaned)
	return primary, string(b)
}

func scanCertificate(scanner interface{ Scan(dest ...any) error }) (*model.Certificate, error) {
	var c model.Certificate
	var primaryDomain, domainsJSON string
	var notBefore, notAfter, expiresAt sql.NullTime
	var autoRenew, acmeStaging int
	err := scanner.Scan(
		&c.ID, &c.NodeID, &c.Name, &primaryDomain, &c.Type, &domainsJSON,
		&c.ACMEEmail, &c.ACMEHTTPPort, &acmeStaging,
		&c.DNSProvider, &c.DNSCredsJSON,
		&c.CertPath, &c.KeyPath, &c.CertPEM, &c.KeyPEM, &c.Issuer, &c.Fingerprint,
		&notBefore, &notAfter, &expiresAt, &autoRenew, &c.LastError,
		&c.CreatedAt, &c.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	if c.NodeID <= 0 {
		c.NodeID = 1
	}
	c.AutoRenew = autoRenew != 0
	c.ACMEStaging = acmeStaging != 0
	c.HasDNSCreds = strings.TrimSpace(c.DNSCredsJSON) != "" && strings.TrimSpace(c.DNSCredsJSON) != "{}"
	_ = json.Unmarshal([]byte(domainsJSON), &c.Domains)
	if len(c.Domains) == 0 && primaryDomain != "" {
		c.Domains = []string{primaryDomain}
	}
	if c.Domains == nil {
		c.Domains = []string{}
	}
	if notBefore.Valid {
		t := notBefore.Time.UTC()
		c.NotBefore = &t
	}
	if notAfter.Valid {
		t := notAfter.Time.UTC()
		c.NotAfter = &t
	} else if expiresAt.Valid {
		t := expiresAt.Time.UTC()
		c.NotAfter = &t
	}
	return &c, nil
}

const certSelectColumns = `
	id, node_id, name, domain, cert_type, domains_json,
	acme_email, acme_http_port, acme_staging,
	dns_provider, dns_credentials_enc,
	cert_path, key_path, cert_pem, key_pem, issuer, fingerprint,
	not_before, not_after, expires_at, auto_renew, last_renew_error,
	created_at, updated_at
`

func (s *Store) CreateCertificate(ctx context.Context, c *model.Certificate) error {
	if c.NodeID <= 0 {
		c.NodeID = 1
	}
	primary, domainsJSON := marshalDomains(c.Domains)
	if c.ACMEHTTPPort == "" {
		c.ACMEHTTPPort = "80"
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO certificates (
			node_id, name, domain, cert_type, domains_json,
			acme_email, acme_http_port, acme_staging,
			dns_provider, dns_credentials_enc,
			cert_path, key_path, cert_pem, key_pem, issuer, fingerprint,
			not_before, not_after, expires_at, auto_renew, last_renew_error
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		c.NodeID, c.Name, primary, c.Type, domainsJSON,
		c.ACMEEmail, c.ACMEHTTPPort, boolToInt(c.ACMEStaging),
		c.DNSProvider, c.DNSCredsJSON,
		c.CertPath, c.KeyPath, c.CertPEM, c.KeyPEM, c.Issuer, c.Fingerprint,
		c.NotBefore, c.NotAfter, c.NotAfter, boolToInt(c.AutoRenew), c.LastError,
	)
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	c.ID = id
	saved, err := s.GetCertificate(ctx, id)
	if err == nil {
		*c = *saved
	}
	return nil
}

func (s *Store) GetCertificate(ctx context.Context, id int64) (*model.Certificate, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+certSelectColumns+` FROM certificates WHERE id = ?`, id)
	c, err := scanCertificate(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return c, err
}

// ListCertificates lists certificates for nodeID, or across all nodes when nodeID <= 0.
func (s *Store) ListCertificates(ctx context.Context, nodeID int64) ([]model.Certificate, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil {
		return nil, ErrDBClosed
	}
	var (
		rows *sql.Rows
		err  error
	)
	if nodeID > 0 {
		rows, err = s.db.QueryContext(ctx, `SELECT `+certSelectColumns+` FROM certificates WHERE node_id = ? ORDER BY id ASC`, nodeID)
	} else {
		rows, err = s.db.QueryContext(ctx, `SELECT `+certSelectColumns+` FROM certificates ORDER BY node_id ASC, id ASC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	list := make([]model.Certificate, 0)
	for rows.Next() {
		c, err := scanCertificate(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, *c)
	}
	return list, rows.Err()
}

func (s *Store) UpdateCertificate(ctx context.Context, c *model.Certificate) error {
	if c.NodeID <= 0 {
		c.NodeID = 1
	}
	primary, domainsJSON := marshalDomains(c.Domains)
	if c.ACMEHTTPPort == "" {
		c.ACMEHTTPPort = "80"
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE certificates SET
			node_id = ?, name = ?, domain = ?, cert_type = ?, domains_json = ?,
			acme_email = ?, acme_http_port = ?, acme_staging = ?,
			dns_provider = ?, dns_credentials_enc = ?,
			cert_path = ?, key_path = ?, cert_pem = ?, key_pem = ?, issuer = ?, fingerprint = ?,
			not_before = ?, not_after = ?, expires_at = ?, auto_renew = ?, last_renew_error = ?,
			updated_at = CURRENT_TIMESTAMP
		WHERE id = ?
	`,
		c.NodeID, c.Name, primary, c.Type, domainsJSON,
		c.ACMEEmail, c.ACMEHTTPPort, boolToInt(c.ACMEStaging),
		c.DNSProvider, c.DNSCredsJSON,
		c.CertPath, c.KeyPath, c.CertPEM, c.KeyPEM, c.Issuer, c.Fingerprint,
		c.NotBefore, c.NotAfter, c.NotAfter, boolToInt(c.AutoRenew), c.LastError,
		c.ID,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	if updated, err := s.GetCertificate(ctx, c.ID); err == nil {
		*c = *updated
	}
	return nil
}

func (s *Store) CountInboundsByCertificate(ctx context.Context, certID int64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM inbounds WHERE certificate_id = ?`, certID).Scan(&n)
	return n, err
}

func (s *Store) ClearInboundCertificateRefs(ctx context.Context, certID int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE inbounds SET certificate_id = NULL, updated_at = CURRENT_TIMESTAMP WHERE certificate_id = ?`, certID)
	return err
}

func (s *Store) DeleteCertificate(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM certificates WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// --- Members CRUD ---

const memberSelectColumns = `
	id, name, enabled, uuid, password, ss2022_key, ss2022_key16, ss2022_key32,
	sub_token, upload_bytes, download_bytes, remark, created_at, updated_at
`

func scanMember(scanner interface{ Scan(dest ...any) error }) (*model.Member, error) {
	var m model.Member
	var enabled int
	var legacySSKey string
	err := scanner.Scan(
		&m.ID, &m.Name, &enabled, &m.UUID, &m.Password,
		&legacySSKey, &m.SS2022Key16, &m.SS2022Key32,
		&m.SubToken, &m.UploadBytes, &m.DownloadBytes, &m.Note,
		&m.CreatedAt, &m.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	m.Enabled = enabled != 0
	if m.SS2022Key16 == "" && legacySSKey != "" {
		m.SS2022Key16 = legacySSKey
	}
	return &m, nil
}

func (s *Store) CreateMember(ctx context.Context, m *model.Member) error {
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO members (name, enabled, uuid, password, ss2022_key, ss2022_key16, ss2022_key32, sub_token, upload_bytes, download_bytes, remark)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, m.Name, boolToInt(m.Enabled), m.UUID, m.Password, m.SS2022Key16, m.SS2022Key16, m.SS2022Key32, m.SubToken, m.UploadBytes, m.DownloadBytes, m.Note)
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	m.ID = id
	if saved, err := s.GetMember(ctx, id); err == nil {
		*m = *saved
	}
	return nil
}

func (s *Store) GetMember(ctx context.Context, id int64) (*model.Member, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+memberSelectColumns+` FROM members WHERE id = ?`, id)
	m, err := scanMember(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return m, err
}

func (s *Store) GetMemberByName(ctx context.Context, name string) (*model.Member, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+memberSelectColumns+` FROM members WHERE name = ?`, name)
	m, err := scanMember(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return m, err
}

func (s *Store) GetMemberBySubToken(ctx context.Context, token string) (*model.Member, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+memberSelectColumns+` FROM members WHERE sub_token = ?`, token)
	m, err := scanMember(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return m, err
}

func (s *Store) ListMembers(ctx context.Context) ([]model.Member, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+memberSelectColumns+` FROM members ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	list := make([]model.Member, 0)
	for rows.Next() {
		m, err := scanMember(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, *m)
	}
	return list, rows.Err()
}

func (s *Store) UpdateMember(ctx context.Context, m *model.Member) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE members
		SET name = ?, enabled = ?, uuid = ?, password = ?, ss2022_key = ?, ss2022_key16 = ?, ss2022_key32 = ?, sub_token = ?, remark = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ?
	`, m.Name, boolToInt(m.Enabled), m.UUID, m.Password, m.SS2022Key16, m.SS2022Key16, m.SS2022Key32, m.SubToken, m.Note, m.ID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	if saved, err := s.GetMember(ctx, m.ID); err == nil {
		*m = *saved
	}
	return nil
}

func (s *Store) ToggleMember(ctx context.Context, id int64) (*model.Member, error) {
	m, err := s.GetMember(ctx, id)
	if err != nil {
		return nil, err
	}
	m.Enabled = !m.Enabled
	if err := s.UpdateMember(ctx, m); err != nil {
		return nil, err
	}
	return m, nil
}

func (s *Store) DeleteMember(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM members WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// --- Inbounds CRUD ---

const inboundSelectColumns = `
	id, node_id, name, tag, protocol, enabled, listen, listen_port, config_json,
	certificate_id, member_bind_mode, member_ids_json,
	external_host, external_port, external_entries_json,
	upload_bytes, download_bytes, created_at, updated_at
`

func scanInbound(scanner interface{ Scan(dest ...any) error }) (*model.Inbound, error) {
	var in model.Inbound
	var enabled int
	var certID sql.NullInt64
	var cfgJSON, memberIDsJSON, extraEntriesJSON string
	err := scanner.Scan(
		&in.ID, &in.NodeID, &in.Name, &in.Tag, &in.Protocol, &enabled,
		&in.Listen, &in.ListenPort, &cfgJSON,
		&certID, &in.MemberMode, &memberIDsJSON,
		&in.ExternalHost, &in.ExternalPort, &extraEntriesJSON,
		&in.UploadBytes, &in.DownloadBytes, &in.CreatedAt, &in.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	if in.NodeID <= 0 {
		in.NodeID = 1
	}
	in.Enabled = enabled != 0
	if certID.Valid {
		v := certID.Int64
		in.CertificateID = &v
	}
	cfgJSON = strings.TrimSpace(cfgJSON)
	if cfgJSON == "" {
		cfgJSON = "{}"
	}
	in.Settings = json.RawMessage(cfgJSON)
	if in.MemberMode == "" {
		in.MemberMode = "all"
	}
	_ = json.Unmarshal([]byte(memberIDsJSON), &in.MemberIDs)
	if in.MemberIDs == nil {
		in.MemberIDs = []int64{}
	}
	_ = json.Unmarshal([]byte(extraEntriesJSON), &in.ExtraEntries)
	if in.ExtraEntries == nil {
		in.ExtraEntries = []model.ExtraEntry{}
	}
	return &in, nil
}

func normalizeInboundDefaults(in *model.Inbound) (cfgJSON, memberIDsJSON, extraEntriesJSON string) {
	if in.NodeID <= 0 {
		in.NodeID = 1
	}
	if strings.TrimSpace(in.Listen) == "" {
		in.Listen = "::"
	}
	if len(in.Settings) == 0 || strings.TrimSpace(string(in.Settings)) == "" {
		in.Settings = json.RawMessage("{}")
	}
	cfgJSON = string(in.Settings)
	if in.MemberMode != "selected" {
		in.MemberMode = "all"
	}
	if in.MemberIDs == nil {
		in.MemberIDs = []int64{}
	}
	mb, _ := json.Marshal(in.MemberIDs)
	memberIDsJSON = string(mb)

	if in.ExtraEntries == nil {
		in.ExtraEntries = []model.ExtraEntry{}
	}
	eb, _ := json.Marshal(in.ExtraEntries)
	extraEntriesJSON = string(eb)
	return cfgJSON, memberIDsJSON, extraEntriesJSON
}

func (s *Store) CreateInbound(ctx context.Context, in *model.Inbound) error {
	cfgJSON, memberIDsJSON, extraEntriesJSON := normalizeInboundDefaults(in)
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO inbounds (
			node_id, name, tag, protocol, enabled, listen, listen_port, config_json,
			certificate_id, member_bind_mode, member_ids_json,
			external_host, external_port, external_entries_json
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		in.NodeID, in.Name, in.Tag, in.Protocol, boolToInt(in.Enabled), in.Listen, in.ListenPort, cfgJSON,
		in.CertificateID, in.MemberMode, memberIDsJSON,
		in.ExternalHost, in.ExternalPort, extraEntriesJSON,
	)
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	in.ID = id
	if saved, err := s.GetInbound(ctx, id); err == nil {
		*in = *saved
	}
	return nil
}

func (s *Store) GetInbound(ctx context.Context, id int64) (*model.Inbound, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+inboundSelectColumns+` FROM inbounds WHERE id = ?`, id)
	in, err := scanInbound(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return in, err
}

func (s *Store) GetInboundByTag(ctx context.Context, nodeID int64, tag string) (*model.Inbound, error) {
	if nodeID <= 0 {
		nodeID = 1
	}
	row := s.db.QueryRowContext(ctx, `SELECT `+inboundSelectColumns+` FROM inbounds WHERE node_id = ? AND tag = ?`, nodeID, tag)
	in, err := scanInbound(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return in, err
}

// ListInbounds lists inbounds for nodeID, or across all nodes when nodeID <= 0.
func (s *Store) ListInbounds(ctx context.Context, nodeID int64) ([]model.Inbound, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if nodeID > 0 {
		rows, err = s.db.QueryContext(ctx, `SELECT `+inboundSelectColumns+` FROM inbounds WHERE node_id = ? ORDER BY id ASC`, nodeID)
	} else {
		rows, err = s.db.QueryContext(ctx, `SELECT `+inboundSelectColumns+` FROM inbounds ORDER BY node_id ASC, id ASC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	list := make([]model.Inbound, 0)
	for rows.Next() {
		in, err := scanInbound(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, *in)
	}
	return list, rows.Err()
}

func (s *Store) UpdateInbound(ctx context.Context, in *model.Inbound) error {
	cfgJSON, memberIDsJSON, extraEntriesJSON := normalizeInboundDefaults(in)
	res, err := s.db.ExecContext(ctx, `
		UPDATE inbounds SET
			node_id = ?, name = ?, tag = ?, protocol = ?, enabled = ?, listen = ?, listen_port = ?, config_json = ?,
			certificate_id = ?, member_bind_mode = ?, member_ids_json = ?,
			external_host = ?, external_port = ?, external_entries_json = ?,
			updated_at = CURRENT_TIMESTAMP
		WHERE id = ?
	`,
		in.NodeID, in.Name, in.Tag, in.Protocol, boolToInt(in.Enabled), in.Listen, in.ListenPort, cfgJSON,
		in.CertificateID, in.MemberMode, memberIDsJSON,
		in.ExternalHost, in.ExternalPort, extraEntriesJSON,
		in.ID,
	)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	if saved, err := s.GetInbound(ctx, in.ID); err == nil {
		*in = *saved
	}
	return nil
}

func (s *Store) ToggleInbound(ctx context.Context, id int64) (*model.Inbound, error) {
	in, err := s.GetInbound(ctx, id)
	if err != nil {
		return nil, err
	}
	in.Enabled = !in.Enabled
	if err := s.UpdateInbound(ctx, in); err != nil {
		return nil, err
	}
	return in, nil
}

func (s *Store) DeleteInbound(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM inbounds WHERE id = ?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// --- Traffic Stats ---

// RecordTrafficDeltas upserts hourly and daily traffic buckets scoped to nodeID and increments member/inbound totals.
func (s *Store) RecordTrafficDeltas(ctx context.Context, nodeID int64, now time.Time, deltas []TrafficDeltaInput) error {
	if len(deltas) == 0 {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil {
		return ErrDBClosed
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if nodeID <= 0 {
		nodeID = 1
	}
	nowUTC := now.UTC()
	hourBucket := time.Date(nowUTC.Year(), nowUTC.Month(), nowUTC.Day(), nowUTC.Hour(), 0, 0, 0, time.UTC)
	dayBucket := time.Date(nowUTC.Year(), nowUTC.Month(), nowUTC.Day(), 0, 0, 0, 0, time.UTC)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}

	upsertStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO traffic_stats (node_id, member_id, inbound_id, member_name, inbound_tag, granularity, bucket_time, upload_bytes, download_bytes)
		VALUES (
			?,
			(SELECT id FROM members WHERE name = ? LIMIT 1),
			(SELECT id FROM inbounds WHERE node_id = ? AND tag = ? LIMIT 1),
			?, ?, ?, ?, ?, ?
		)
		ON CONFLICT(node_id, member_name, inbound_tag, granularity, bucket_time) DO UPDATE SET
			member_id = COALESCE(traffic_stats.member_id, excluded.member_id),
			inbound_id = COALESCE(traffic_stats.inbound_id, excluded.inbound_id),
			upload_bytes = traffic_stats.upload_bytes + excluded.upload_bytes,
			download_bytes = traffic_stats.download_bytes + excluded.download_bytes
	`)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	defer upsertStmt.Close()

	memberUpd, err := tx.PrepareContext(ctx, `
		UPDATE members SET upload_bytes = upload_bytes + ?, download_bytes = download_bytes + ?, updated_at = CURRENT_TIMESTAMP
		WHERE name = ?
	`)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	defer memberUpd.Close()

	inboundUpd, err := tx.PrepareContext(ctx, `
		UPDATE inbounds SET upload_bytes = upload_bytes + ?, download_bytes = download_bytes + ?, updated_at = CURRENT_TIMESTAMP
		WHERE node_id = ? AND tag = ?
	`)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	defer inboundUpd.Close()

	for _, d := range deltas {
		if d.Upload <= 0 && d.Download <= 0 {
			continue
		}
		// Normalize ShadowTLS detour tags back to the parent inbound tag if present
		inboundTag := strings.TrimSuffix(d.InboundTag, "-detour")
		if _, err := upsertStmt.ExecContext(ctx, nodeID, d.MemberName, nodeID, inboundTag, d.MemberName, inboundTag, "hour", hourBucket, d.Upload, d.Download); err != nil {
			_ = tx.Rollback()
			return err
		}
		if _, err := upsertStmt.ExecContext(ctx, nodeID, d.MemberName, nodeID, inboundTag, d.MemberName, inboundTag, "day", dayBucket, d.Upload, d.Download); err != nil {
			_ = tx.Rollback()
			return err
		}
		if d.MemberName != "" {
			if _, err := memberUpd.ExecContext(ctx, d.Upload, d.Download, d.MemberName); err != nil {
				_ = tx.Rollback()
				return err
			}
		}
		if inboundTag != "" {
			if _, err := inboundUpd.ExecContext(ctx, d.Upload, d.Download, nodeID, inboundTag); err != nil {
				_ = tx.Rollback()
				return err
			}
		}
	}

	return tx.Commit()
}

// TrafficTotalsByNode returns cumulative persisted [upload, download] bytes per node_id.
func (s *Store) TrafficTotalsByNode(ctx context.Context) (map[int64][2]int64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil {
		return nil, ErrDBClosed
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT
			n.id,
			MAX(
				COALESCE((SELECT SUM(ts.upload_bytes) FROM traffic_stats ts WHERE ts.node_id = n.id AND ts.granularity = 'day'), 0),
				COALESCE((SELECT SUM(ib.upload_bytes) FROM inbounds ib WHERE ib.node_id = n.id), 0)
			) AS up_bytes,
			MAX(
				COALESCE((SELECT SUM(ts.download_bytes) FROM traffic_stats ts WHERE ts.node_id = n.id AND ts.granularity = 'day'), 0),
				COALESCE((SELECT SUM(ib.download_bytes) FROM inbounds ib WHERE ib.node_id = n.id), 0)
			) AS down_bytes
		FROM nodes n
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	res := make(map[int64][2]int64)
	for rows.Next() {
		var id, up, down int64
		if err := rows.Scan(&id, &up, &down); err != nil {
			return nil, err
		}
		res[id] = [2]int64{up, down}
	}
	return res, rows.Err()
}

func (s *Store) ListTrafficStats(ctx context.Context, granularity string, since time.Time, limit int) ([]model.TrafficStat, error) {
	if granularity == "" {
		granularity = "hour"
	}
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, node_id, member_id, inbound_id, member_name, inbound_tag, granularity, bucket_time, upload_bytes, download_bytes
		FROM traffic_stats
		WHERE granularity = ? AND bucket_time >= ?
		ORDER BY bucket_time ASC
		LIMIT ?
	`, granularity, since.UTC(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	list := make([]model.TrafficStat, 0)
	for rows.Next() {
		var ts model.TrafficStat
		var mID, iID sql.NullInt64
		if err := rows.Scan(&ts.ID, &ts.NodeID, &mID, &iID, &ts.MemberName, &ts.InboundTag, &ts.Granularity, &ts.BucketTime, &ts.UploadBytes, &ts.DownloadBytes); err != nil {
			return nil, err
		}
		if mID.Valid {
			v := mID.Int64
			ts.MemberID = &v
		}
		if iID.Valid {
			v := iID.Int64
			ts.InboundID = &v
		}
		list = append(list, ts)
	}
	return list, rows.Err()
}

// GetTrafficStats queries aggregated time-series buckets (24h hourly, 7d/30d daily)
// along with per-member, per-inbound, and per-node traffic breakdowns.
func (s *Store) GetTrafficStats(ctx context.Context, rangeKey string, nodeID, memberID, inboundID int64) (model.TrafficStatsResponse, error) {
	now := time.Now().UTC()
	var granularity string
	var since time.Time

	switch strings.ToLower(strings.TrimSpace(rangeKey)) {
	case "7d":
		rangeKey = "7d"
		granularity = "day"
		since = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -6)
	case "30d":
		rangeKey = "30d"
		granularity = "day"
		since = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -29)
	default:
		rangeKey = "24h"
		granularity = "hour"
		since = time.Date(now.Year(), now.Month(), now.Day(), now.Hour(), 0, 0, 0, time.UTC).Add(-23 * time.Hour)
	}

	resp := model.TrafficStatsResponse{
		Range:     rangeKey,
		Series:    make([]model.TrafficSeriesPoint, 0),
		ByMember:  make([]model.MemberTrafficItem, 0),
		ByInbound: make([]model.InboundTrafficItem, 0),
		ByNode:    make([]model.NodeTrafficItem, 0),
	}

	// Build filtered time series query
	var where []string
	var args []any
	where = append(where, "granularity = ?", "bucket_time >= ?")
	args = append(args, granularity, since)
	if nodeID > 0 {
		where = append(where, "node_id = ?")
		args = append(args, nodeID)
	}
	if memberID > 0 {
		where = append(where, "member_id = ?")
		args = append(args, memberID)
	}
	if inboundID > 0 {
		where = append(where, "inbound_id = ?")
		args = append(args, inboundID)
	}

	seriesQuery := `
		SELECT bucket_time, COALESCE(SUM(upload_bytes), 0), COALESCE(SUM(download_bytes), 0)
		FROM traffic_stats
		WHERE ` + strings.Join(where, " AND ") + `
		GROUP BY bucket_time
		ORDER BY bucket_time ASC
	`
	rows, err := s.db.QueryContext(ctx, seriesQuery, args...)
	if err != nil {
		return resp, err
	}
	for rows.Next() {
		var bt time.Time
		var up, down int64
		if err := rows.Scan(&bt, &up, &down); err != nil {
			_ = rows.Close()
			return resp, err
		}
		resp.Series = append(resp.Series, model.TrafficSeriesPoint{
			BucketTime:    bt.UTC().Format(time.RFC3339),
			UploadBytes:   up,
			DownloadBytes: down,
		})
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return resp, err
	}
	_ = rows.Close()

	// By member breakdown
	mQuery := `SELECT id, name, upload_bytes, download_bytes FROM members`
	var mArgs []any
	if memberID > 0 {
		mQuery += ` WHERE id = ?`
		mArgs = append(mArgs, memberID)
	}
	mQuery += ` ORDER BY (upload_bytes + download_bytes) DESC, id ASC`
	mRows, err := s.db.QueryContext(ctx, mQuery, mArgs...)
	if err != nil {
		return resp, err
	}
	for mRows.Next() {
		var item model.MemberTrafficItem
		if err := mRows.Scan(&item.ID, &item.Name, &item.UploadBytes, &item.DownloadBytes); err != nil {
			_ = mRows.Close()
			return resp, err
		}
		resp.ByMember = append(resp.ByMember, item)
	}
	_ = mRows.Close()

	// By inbound breakdown
	iQuery := `SELECT id, node_id, name, tag, protocol, upload_bytes, download_bytes FROM inbounds`
	var iConds []string
	var iArgs []any
	if nodeID > 0 {
		iConds = append(iConds, "node_id = ?")
		iArgs = append(iArgs, nodeID)
	}
	if inboundID > 0 {
		iConds = append(iConds, "id = ?")
		iArgs = append(iArgs, inboundID)
	}
	if len(iConds) > 0 {
		iQuery += ` WHERE ` + strings.Join(iConds, " AND ")
	}
	iQuery += ` ORDER BY (upload_bytes + download_bytes) DESC, id ASC`
	iRows, err := s.db.QueryContext(ctx, iQuery, iArgs...)
	if err != nil {
		return resp, err
	}
	for iRows.Next() {
		var item model.InboundTrafficItem
		if err := iRows.Scan(&item.ID, &item.NodeID, &item.Name, &item.Tag, &item.Protocol, &item.UploadBytes, &item.DownloadBytes); err != nil {
			_ = iRows.Close()
			return resp, err
		}
		resp.ByInbound = append(resp.ByInbound, item)
	}
	_ = iRows.Close()

	// By node breakdown scoped to the selected range (24h hourly / 7d & 30d daily).
	nQuery := `
		SELECT
			n.id,
			n.name,
			n.is_local,
			COALESCE((SELECT SUM(ts.upload_bytes) FROM traffic_stats ts WHERE ts.node_id = n.id AND ts.granularity = ? AND ts.bucket_time >= ?), 0) AS up_bytes,
			COALESCE((SELECT SUM(ts.download_bytes) FROM traffic_stats ts WHERE ts.node_id = n.id AND ts.granularity = ? AND ts.bucket_time >= ?), 0) AS down_bytes
		FROM nodes n
	`
	nArgs := []any{granularity, since, granularity, since}
	if nodeID > 0 {
		nQuery += ` WHERE n.id = ?`
		nArgs = append(nArgs, nodeID)
	}
	nQuery += ` ORDER BY (up_bytes + down_bytes) DESC, n.is_local DESC, n.id ASC`
	nRows, err := s.db.QueryContext(ctx, nQuery, nArgs...)
	if err != nil {
		return resp, err
	}
	for nRows.Next() {
		var item model.NodeTrafficItem
		var isLocal int
		if err := nRows.Scan(&item.ID, &item.Name, &isLocal, &item.UploadBytes, &item.DownloadBytes); err != nil {
			_ = nRows.Close()
			return resp, err
		}
		item.IsLocal = isLocal != 0
		resp.ByNode = append(resp.ByNode, item)
	}
	_ = nRows.Close()

	return resp, nil
}

// ResetTraffic resets cumulative and bucketed traffic counters for all, a member, an inbound, or a node.
func (s *Store) ResetTraffic(ctx context.Context, scope string, id int64) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}

	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "all":
		if _, err := tx.ExecContext(ctx, `UPDATE members SET upload_bytes = 0, download_bytes = 0, updated_at = CURRENT_TIMESTAMP`); err != nil {
			_ = tx.Rollback()
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE inbounds SET upload_bytes = 0, download_bytes = 0, updated_at = CURRENT_TIMESTAMP`); err != nil {
			_ = tx.Rollback()
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM traffic_stats`); err != nil {
			_ = tx.Rollback()
			return err
		}
	case "member":
		if id <= 0 {
			_ = tx.Rollback()
			return errors.New("member id is required")
		}
		res, err := tx.ExecContext(ctx, `UPDATE members SET upload_bytes = 0, download_bytes = 0, updated_at = CURRENT_TIMESTAMP WHERE id = ?`, id)
		if err != nil {
			_ = tx.Rollback()
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			_ = tx.Rollback()
			return ErrNotFound
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM traffic_stats WHERE member_id = ? OR member_name = (SELECT name FROM members WHERE id = ?)`, id, id); err != nil {
			_ = tx.Rollback()
			return err
		}
	case "inbound":
		if id <= 0 {
			_ = tx.Rollback()
			return errors.New("inbound id is required")
		}
		res, err := tx.ExecContext(ctx, `UPDATE inbounds SET upload_bytes = 0, download_bytes = 0, updated_at = CURRENT_TIMESTAMP WHERE id = ?`, id)
		if err != nil {
			_ = tx.Rollback()
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			_ = tx.Rollback()
			return ErrNotFound
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM traffic_stats WHERE inbound_id = ?`, id); err != nil {
			_ = tx.Rollback()
			return err
		}
	case "node":
		if id <= 0 {
			_ = tx.Rollback()
			return errors.New("node id is required")
		}
		if _, err := tx.ExecContext(ctx, `UPDATE inbounds SET upload_bytes = 0, download_bytes = 0, updated_at = CURRENT_TIMESTAMP WHERE node_id = ?`, id); err != nil {
			_ = tx.Rollback()
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM traffic_stats WHERE node_id = ?`, id); err != nil {
			_ = tx.Rollback()
			return err
		}
	default:
		_ = tx.Rollback()
		return errors.New("scope must be 'all', 'member', 'inbound', or 'node'")
	}

	return tx.Commit()
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
