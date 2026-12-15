package daos

import (
	"context"
	"errors"
	"mashi-go/data/models/img"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"mashi-go/data/db"
)

const (
	imagesCreateTable = `
		CREATE TABLE IF NOT EXISTS images (
			url VARCHAR(1000) PRIMARY KEY,
			data BYTEA,
			type VARCHAR(255) NOT NULL
		);`

	imagesUpsert = `
		INSERT INTO images (url, data, type) VALUES ($1, $2, $3)
		ON CONFLICT (url) DO UPDATE SET data = EXCLUDED.data, type = EXCLUDED.type;`

	imagesSelectData = `SELECT data FROM images WHERE url = $1`
	imagesSelectType = `SELECT type FROM images WHERE url = $1`
)

type ImageDao struct {
	pool *pgxpool.Pool
}

func NewImageDao(ctx context.Context) (*ImageDao, error) {
	pool, err := db.Pool(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := pool.Exec(ctx, imagesCreateTable); err != nil {
		return nil, err
	}
	return &ImageDao{pool: pool}, nil
}

// AddImage inserts or replaces the image stored for url.
func (d *ImageDao) AddImage(ctx context.Context, url string, data []byte, t img.ImageType) error {
	_, err := d.pool.Exec(ctx, imagesUpsert, url, data, string(t))
	return err
}

// GetImage returns the image bytes, or ErrNotFound.
func (d *ImageDao) GetImage(ctx context.Context, url string) ([]byte, error) {
	var data []byte
	err := d.pool.QueryRow(ctx, imagesSelectData, url).Scan(&data)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return data, err
}

// GetImageType returns the stored image type, or ErrNotFound if there is no
// row for url or the stored value is not a known type.
func (d *ImageDao) GetImageType(ctx context.Context, url string) (img.ImageType, error) {
	var name string
	err := d.pool.QueryRow(ctx, imagesSelectType, url).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return img.Unknown, ErrNotFound
	}
	if err != nil {
		return img.Unknown, err
	}

	t := img.ImageType(name)
	switch t {
	case img.Png, img.Apng, img.Gif, img.Webp, img.Svg, img.Jpeg, img.Unknown:
		return t, nil
	default:
		return img.Unknown, ErrNotFound
	}
}
