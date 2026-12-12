// Package database configures and opens the PostgreSQL connection pool.
package database

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"os"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

type Config struct {
	URL             string
	MaxOpenConns    int
	MaxIdleConns    int
	ConnMaxLifetime time.Duration
	ConnMaxIdleTime time.Duration
}

// DefaultConfig loads connection settings from DATABASE_URL or local defaults.
func DefaultConfig() Config {
	dbURL := os.Getenv("DATABASE_URL")
	if dbURL == "" {
		dbURL = "postgres://eshop_admin:eshop_secure_password_2026@localhost:5432/Eshop?sslmode=disable"
	}

	return Config{
		URL:             dbURL,
		MaxOpenConns:    50,
		MaxIdleConns:    25,
		ConnMaxLifetime: 30 * time.Minute,
		ConnMaxIdleTime: 5 * time.Minute,
	}
}

// DB wraps the standard *sql.DB pool.
type DB struct {
	*sql.DB
}

// Connect opens a PostgreSQL connection pool via pgx and verifies connectivity with PingContext.
func Connect(ctx context.Context, cfg Config) (*DB, error) {
	db, err := sql.Open("pgx", cfg.URL)
	if err != nil {
		return nil, fmt.Errorf("open postgres pool: %w", err)
	}

	db.SetMaxOpenConns(cfg.MaxOpenConns)
	db.SetMaxIdleConns(cfg.MaxIdleConns)
	db.SetConnMaxLifetime(cfg.ConnMaxLifetime)
	db.SetConnMaxIdleTime(cfg.ConnMaxIdleTime)

	pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	if err := db.PingContext(pingCtx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}

	log.Println("[DATABASE] Connected to PostgreSQL")
	return &DB{DB: db}, nil
}

// Healthy returns true when the underlying pool responds to PingContext.
func (d *DB) Healthy(ctx context.Context) bool {
	if d == nil || d.DB == nil {
		return false
	}
	pingCtx, cancel := context.WithTimeout(ctx, 1*time.Second)
	defer cancel()
	return d.PingContext(pingCtx) == nil
}

// ExecSQLFile executes a SQL script file against the database connection pool.
func (d *DB) ExecSQLFile(ctx context.Context, path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read sql file %s: %w", path, err)
	}
	if _, err := d.ExecContext(ctx, string(raw)); err != nil {
		return fmt.Errorf("exec sql file %s: %w", path, err)
	}
	return nil
}
