package db

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
)

const currentSchemaVersion = 5

const (
	ReasonDependency = 0
	ReasonManual     = 1
	ReasonBuildTemp  = 2
)

type DB struct {
	conn *sql.DB
}

type InstalledPackage struct {
	Name          string
	Arch          string
	Version       string
	Status        string // installed | config-files
	InstallReason int
	Pinned        bool
	InstallSize   int64
	InstallTime   int64
	Repository    string
	MetaJSON      string
}

// FileRecord/FileOwner/TxHistory/TransactionFileRecord are shared data types;
// their persistent storage now lives under var/lib/fmpm/info and history.log.
type FileRecord struct {
	Path     string
	Type     string
	Mode     int64
	UID      int
	GID      int
	Size     int64
	SHA256   string
	IsConfig bool
}

type FileOwner struct {
	PkgName string
	PkgArch string
}

type TxHistory struct {
	ID        int64
	Timestamp int64
	Success   bool
	Mode      string
}

type TransactionFileRecord struct {
	TxID    int64
	PkgName string
	PkgArch string
	Path    string
	Action  string
	State   string
	SHA256  string
}

func Open(path string) (*DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return nil, err
	}
	dsn := path + "?_journal_mode=WAL&_busy_timeout=5000&_foreign_keys=on"
	conn, err := sql.Open(sqliteDriverName, dsn)
	if err != nil {
		return nil, err
	}
	for _, p := range []string{
		`PRAGMA journal_mode=WAL`,
		`PRAGMA foreign_keys=ON`,
		`PRAGMA busy_timeout=5000`,
	} {
		if _, err := conn.Exec(p); err != nil {
			conn.Close()
			return nil, fmt.Errorf("exec %s: %w", p, err)
		}
	}
	if err := migrate(conn); err != nil {
		conn.Close()
		return nil, err
	}
	return &DB{conn: conn}, nil
}

func (d *DB) Close() error { return d.conn.Close() }

func (d *DB) Tx(fn func(tx *sql.Tx) error) error {
	tx, err := d.conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func migrate(conn *sql.DB) error {
	var ver int
	if err := conn.QueryRow(`PRAGMA user_version`).Scan(&ver); err != nil {
		return err
	}
	if ver >= currentSchemaVersion {
		return nil
	}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS packages (
			name           TEXT NOT NULL,
			arch           TEXT NOT NULL,
			version        TEXT NOT NULL,
			status         TEXT NOT NULL DEFAULT 'installed',
			install_reason INTEGER NOT NULL DEFAULT 0,
			pinned         INTEGER NOT NULL DEFAULT 0,
			install_size   INTEGER NOT NULL DEFAULT 0,
			install_time   INTEGER NOT NULL,
			repository     TEXT NOT NULL DEFAULT '',
			meta_json      TEXT NOT NULL,
			PRIMARY KEY (name, arch)
		)`,
		`DROP TABLE IF EXISTS transaction_files`,
		`DROP TABLE IF EXISTS transaction_items`,
		`DROP TABLE IF EXISTS transactions`,
		`DROP TABLE IF EXISTS pending_triggers`,
		`DROP TABLE IF EXISTS pkg_protected_files`,
		`DROP TABLE IF EXISTS pkg_hooks`,
		`DROP TABLE IF EXISTS pkg_dirs`,
		`DROP TABLE IF EXISTS pkg_files`,
		`DROP TABLE IF EXISTS file_entries`,
		`DROP TABLE IF EXISTS pkg_relations`,
		`DROP TABLE IF EXISTS repo_commands`,
		`DROP TABLE IF EXISTS repo_packages`,
		`DROP TABLE IF EXISTS repositories`,
	}
	for _, s := range stmts {
		if _, err := conn.Exec(s); err != nil {
			return fmt.Errorf("migrate: %w", err)
		}
	}
	if err := ensureColumn(conn, "packages", "status", "TEXT NOT NULL DEFAULT 'installed'"); err != nil {
		return err
	}
	if _, err := conn.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, currentSchemaVersion)); err != nil {
		return err
	}
	return nil
}

func ensureColumn(conn *sql.DB, table, column, definition string) error {
	rows, err := conn.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notnull, pk int
		var name, ctype string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return err
		}
		if name == column {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = conn.Exec(`ALTER TABLE ` + table + ` ADD COLUMN ` + column + ` ` + definition)
	return err
}

func (d *DB) GetPackage(name, arch string) (*InstalledPackage, error) {
	var p InstalledPackage
	var pinned int
	err := d.conn.QueryRow(`
		SELECT name, arch, version, status, install_reason, pinned,
		       install_size, install_time, repository, meta_json
		FROM packages WHERE name = ? AND arch = ?
	`, name, arch).Scan(
		&p.Name, &p.Arch, &p.Version, &p.Status, &p.InstallReason,
		&pinned, &p.InstallSize, &p.InstallTime, &p.Repository, &p.MetaJSON,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	p.Pinned = pinned == 1
	return &p, nil
}

func (d *DB) ListPackages() ([]InstalledPackage, error) {
	return d.listPackages("")
}

func (d *DB) ListInstalledPackages() ([]InstalledPackage, error) {
	return d.listPackages("installed")
}

func (d *DB) listPackages(status string) ([]InstalledPackage, error) {
	query := `SELECT name, arch, version, status, install_reason, pinned, install_size, install_time, repository, meta_json FROM packages`
	args := []any{}
	if status != "" {
		query += ` WHERE status = ?`
		args = append(args, status)
	}
	query += ` ORDER BY name, arch`
	rows, err := d.conn.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []InstalledPackage
	for rows.Next() {
		var p InstalledPackage
		var pinned int
		if err := rows.Scan(
			&p.Name, &p.Arch, &p.Version, &p.Status, &p.InstallReason,
			&pinned, &p.InstallSize, &p.InstallTime, &p.Repository, &p.MetaJSON,
		); err != nil {
			return nil, err
		}
		p.Pinned = pinned == 1
		out = append(out, p)
	}
	return out, rows.Err()
}

func (d *DB) SetPinned(name, arch string, pinned bool) error {
	v := 0
	if pinned {
		v = 1
	}
	_, err := d.conn.Exec(`UPDATE packages SET pinned = ? WHERE name = ? AND (arch = ? OR ? = '')`, v, name, arch, arch)
	return err
}

func (d *DB) Conn() *sql.DB { return d.conn }
