// Package testmysql gives tests a temporary MySQL database.
//
// Tests using it are skipped unless MYSQL_TEST_ADDR names a server
// (host:port) where MYSQL_TEST_USER (default root) with MYSQL_TEST_PASSWORD
// may create and drop databases. Never point it at a production server.
package testmysql

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"net"
	"os"
	"regexp"
	"strconv"
	"testing"

	"github.com/go-sql-driver/mysql"
)

// DB is a temporary database, dropped when the test ends.
type DB struct {
	// Admin is a connection to the database with full rights, foreign-key
	// checks off and a lenient SQL mode, for loading schemas and seed rows.
	Admin *sql.DB

	Name     string
	Host     string
	Port     int
	User     string
	Password string
}

// New creates a fresh database, or skips the test when no server is set.
func New(t *testing.T) *DB {
	t.Helper()
	addr := os.Getenv("MYSQL_TEST_ADDR")
	if addr == "" {
		t.Skip("set MYSQL_TEST_ADDR (host:port of a disposable MySQL server) to run MySQL tests")
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("MYSQL_TEST_ADDR: %v", err)
	}
	port, _ := strconv.Atoi(portStr)
	user := os.Getenv("MYSQL_TEST_USER")
	if user == "" {
		user = "root"
	}
	pass := os.Getenv("MYSQL_TEST_PASSWORD")

	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	name := "test_" + hex.EncodeToString(suffix)

	cfg := mysql.NewConfig()
	cfg.Net, cfg.Addr, cfg.User, cfg.Passwd = "tcp", addr, user, pass
	root, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := root.Exec("CREATE DATABASE `" + name + "`"); err != nil {
		root.Close()
		t.Fatalf("create test database: %v", err)
	}

	cfg.DBName = name
	cfg.MultiStatements = true
	cfg.ParseTime = true
	cfg.Params = map[string]string{"foreign_key_checks": "0", "sql_mode": "''"}
	admin, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		admin.Close()
		_, _ = root.Exec("DROP DATABASE `" + name + "`")
		root.Close()
	})

	return &DB{Admin: admin, Name: name, Host: host, Port: port, User: user, Password: pass}
}

// Exec runs SQL statements (several may be separated by semicolons).
func (d *DB) Exec(t *testing.T, statements string) {
	t.Helper()
	if _, err := d.Admin.Exec(statements); err != nil {
		t.Fatalf("exec: %v", err)
	}
}

var mariaCollation = regexp.MustCompile(`utf8mb([34])_uca1400_ai_ci`)

// LoadDump loads a phpMyAdmin/mysqldump schema file, or skips the test if
// the file is missing. MariaDB-only collations are swapped for MySQL ones.
func (d *DB) LoadDump(t *testing.T, path string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("schema dump %s not available: %v", path, err)
	}
	sqlText := mariaCollation.ReplaceAllString(string(data), "utf8mb${1}_unicode_ci")
	if _, err := d.Admin.Exec(sqlText); err != nil {
		t.Fatalf("load %s: %v", path, err)
	}
}
