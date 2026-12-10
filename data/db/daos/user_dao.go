package daos

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"mashi-go/data/db"
)

// PostgreSQL error code 23505 = unique_violation.
const pgUniqueViolation = "23505"

const (
	usersCreateTable = `
		CREATE TABLE IF NOT EXISTS users (
			id BIGINT PRIMARY KEY,
			wallet VARCHAR(128) NOT NULL UNIQUE,
			reaction_count INT DEFAULT 0
		);`

	usersUpsertWallet = `
		INSERT INTO users (id, wallet)
		VALUES ($1, $2)
		ON CONFLICT (id)
		DO UPDATE SET wallet = EXCLUDED.wallet;`

	usersDelete         = `DELETE FROM users WHERE id = $1`
	usersSelectWallet   = `SELECT wallet FROM users WHERE id = $1`
	usersSelectIDWallet = `SELECT id FROM users WHERE wallet = $1`
	usersExistsWallet   = `SELECT EXISTS (SELECT 1 FROM users WHERE wallet = $1)`
)

type UserDao struct {
	pool *pgxpool.Pool
}

func NewUserDao(ctx context.Context) (*UserDao, error) {
	pool, err := db.Pool(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := pool.Exec(ctx, usersCreateTable); err != nil {
		return nil, err
	}
	return &UserDao{pool: pool}, nil
}

// ConnectWallet links wallet to userID. Returns ErrWalletAlreadyRegistered
// if the wallet already belongs to a different user.
func (d *UserDao) ConnectWallet(ctx context.Context, userID int64, wallet string) error {
	_, err := d.pool.Exec(ctx, usersUpsertWallet, userID, wallet)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == pgUniqueViolation {
		return ErrWalletAlreadyRegistered
	}
	return err
}

func (d *UserDao) DisconnectWallet(ctx context.Context, userID int64) error {
	_, err := d.pool.Exec(ctx, usersDelete, userID)
	return err
}

// GetWallet returns the user's wallet, or ErrNotFound.
func (d *UserDao) GetWallet(ctx context.Context, userID int64) (string, error) {
	var wallet string
	err := d.pool.QueryRow(ctx, usersSelectWallet, userID).Scan(&wallet)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return wallet, err
}

// GetIDByWallet returns the user ID for wallet, or ErrNotFound.
func (d *UserDao) GetIDByWallet(ctx context.Context, wallet string) (int64, error) {
	var id int64
	err := d.pool.QueryRow(ctx, usersSelectIDWallet, wallet).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	return id, err
}

// Exists reports whether wallet is registered.
func (d *UserDao) Exists(ctx context.Context, wallet string) (bool, error) {
	var exists bool
	err := d.pool.QueryRow(ctx, usersExistsWallet, wallet).Scan(&exists)
	return exists, err
}
