package entities

import (
	"mashi-go/data/models/img"
)

type Image struct {
	URL  string
	Data []byte
	Type img.ImageType
}
