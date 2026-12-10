package db

import (
	"context"
	"fmt"
	"log"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"mashi-go/utils/config/constants"
)

var (
	mu   sync.Mutex
	pool *pgxpool.Pool
)

// Pool returns the shared connection pool, creating it (and the database,
// if missing) on first use. Safe for concurrent use.
func Pool(ctx context.Context) (*pgxpool.Pool, error) {
	mu.Lock()
	defer mu.Unlock()

	if pool != nil {
		return pool, nil
	}

	if err := ensureDatabase(ctx); err != nil {
		return nil, err
	}

	cfg, err := pgxpool.ParseConfig(constants.PostgresUri)
	if err != nil {
		return nil, fmt.Errorf("parse postgres uri: %w", err)
	}
	cfg.ConnConfig.User = constants.PostgresUser
	cfg.ConnConfig.Password = constants.PostgresPassword
	cfg.MaxConns = 10 // READ COMMITTED is Postgres' default isolation level.

	p, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("create pool: %w", err)
	}
	pool = p
	return pool, nil
}

// Close shuts the pool down.
func Close() {
	mu.Lock()
	defer mu.Unlock()
	if pool != nil {
		pool.Close()
		pool = nil
	}
}

// ensureDatabase creates the target database if it does not exist yet.
func ensureDatabase(ctx context.Context) error {
	cfg, err := pgx.ParseConfig(constants.PostgresUri)
	if err != nil {
		return fmt.Errorf("parse postgres uri: %w", err)
	}
	cfg.User = constants.PostgresUser
	cfg.Password = constants.PostgresPassword

	dbName := cfg.Database
	cfg.Database = "postgres" // maintenance database

	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return fmt.Errorf("connect to maintenance db: %w", err)
	}
	defer conn.Close(ctx)

	var exists bool
	err = conn.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, dbName,
	).Scan(&exists)
	if err != nil {
		return fmt.Errorf("check database: %w", err)
	}

	if !exists {
		log.Printf("Database '%s' not found. Creating it...", dbName)
		// Identifiers can't be parameterized; Sanitize quotes it safely.
		if _, err := conn.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{dbName}.Sanitize()); err != nil {
			return fmt.Errorf("create database: %w", err)
		}
	}
	return nil
}
