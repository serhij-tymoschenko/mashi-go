package entities

import (
	"time"
	"uuid"
)

type HistoryRecord struct {
	Id        uuid.UUID
	Wallet    string
	Image     []byte
	Timestamp time.Time
}
