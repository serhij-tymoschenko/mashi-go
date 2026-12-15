package daos

import (
	"context"
	"errors"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"mashi-go/data/db"
	"mashi-go/data/db/entities"
)

const (
	historyCreateTable = `
		CREATE TABLE IF NOT EXISTS history (
			id UUID PRIMARY KEY,
			wallet VARCHAR(255) NOT NULL,
			image BYTEA,
			timestamp TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP
		);`

	historyInsert = `
		INSERT INTO history (id, wallet, image, timestamp) VALUES ($1, $2, $3, $4);`

	historySelectByID = `
		SELECT id, wallet, image, timestamp FROM history WHERE id = $1;`

	historySelectByWallet = `
		SELECT id, wallet, image, timestamp FROM history WHERE wallet = $1 ORDER BY timestamp DESC;`

	historySelectByWalletPaginated = `
		SELECT id, wallet, image, timestamp FROM history WHERE wallet = $1 ORDER BY timestamp DESC LIMIT $2 OFFSET $3;`

	historyDelete         = `DELETE FROM history WHERE id = $1;`
	historyDeleteByWallet = `DELETE FROM history WHERE wallet = $1;`
)

type HistoryDao struct {
	pool *pgxpool.Pool
}

func NewHistoryDao(ctx context.Context) (*HistoryDao, error) {
	pool, err := db.Pool(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := pool.Exec(ctx, historyCreateTable); err != nil {
		return nil, err
	}
	return &HistoryDao{pool: pool}, nil
}

// AddHistory stores a record. A zero id or timestamp is replaced by
// a random UUID / the current time respectively.
func (d *HistoryDao) AddHistory(ctx context.Context, id uuid.UUID, wallet string, image []byte, ts time.Time) error {
	if id == uuid.Nil() {
		id = uuid.New()
	}
	if ts.IsZero() {
		ts = time.Now()
	}
	_, err := d.pool.Exec(ctx, historyInsert, [16]byte(id), wallet, image, ts)
	return err
}

// GetHistoryByID returns the record, or ErrNotFound.
func (d *HistoryDao) GetHistoryByID(ctx context.Context, id uuid.UUID) (*entities.HistoryRecord, error) {
	rec, err := scanHistory(d.pool.QueryRow(ctx, historySelectByID, [16]byte(id)))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &rec, nil
}

func (d *HistoryDao) GetHistoryByWallet(ctx context.Context, wallet string) ([]entities.HistoryRecord, error) {
	return d.queryList(ctx, historySelectByWallet, wallet)
}

func (d *HistoryDao) GetHistoryByWalletPaginated(ctx context.Context, wallet string, limit, offset int) ([]entities.HistoryRecord, error) {
	return d.queryList(ctx, historySelectByWalletPaginated, wallet, limit, offset)
}

func (d *HistoryDao) DeleteHistory(ctx context.Context, id uuid.UUID) error {
	_, err := d.pool.Exec(ctx, historyDelete, [16]byte(id))
	return err
}

func (d *HistoryDao) DeleteHistoryByWallet(ctx context.Context, wallet string) error {
	_, err := d.pool.Exec(ctx, historyDeleteByWallet, wallet)
	return err
}

func (d *HistoryDao) queryList(ctx context.Context, query string, args ...any) ([]entities.HistoryRecord, error) {
	rows, err := d.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var results []entities.HistoryRecord
	for rows.Next() {
		rec, err := scanHistory(rows)
		if err != nil {
			return nil, err
		}
		results = append(results, rec)
	}
	return results, rows.Err()
}

func scanHistory(row pgx.Row) (entities.HistoryRecord, error) {
	var rec entities.HistoryRecord
	// uuid.UUID is a [16]byte; scan through that type so pgx handles it natively.
	err := row.Scan((*[16]byte)(&rec.Id), &rec.Wallet, &rec.Image, &rec.Timestamp)
	return rec, err
}
