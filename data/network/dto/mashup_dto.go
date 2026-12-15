package dto

import "mashi-go/data/models/mashup"

type MashupDto struct {
	Wallet    *string        `json:"wallet,omitempty"`
	ID        *string        `json:"id,omitempty"`
	Timestamp *int64         `json:"timestamp,omitempty"`
	Colors    mashup.Colors  `json:"colors"`
	Count     *int           `json:"count,omitempty"`
	Assets    []mashup.Asset `json:"assets"`
}
