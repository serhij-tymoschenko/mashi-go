package mappers

import (
	"mashi-go/data/models/mashup"
	"mashi-go/data/network/dto"
)

func ToMashup(dto dto.MashupDto) mashup.Mashup {
	return mashup.Mashup{
		Colors: dto.Colors,
		Assets: dto.Assets,
	}
}
