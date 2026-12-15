package helpers

import (
	"bytes"
	"strings"

	"mashi-go/data/models/img"
)

func GetMime(imageType img.ImageType) string {
	switch imageType {
	case img.Svg:
		return "image/svg+xml"
	case img.Webp:
		return "image/webp"
	default:
		return ""
	}
}

func GetImageType(data []byte) img.ImageType {
	size := len(data)
	if size < 4 {
		return img.Unknown
	}

	// 0. JPEG: starts with FF D8 FF (the 4th byte varies: E0, E1, DB, ...)
	if data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		return img.Jpeg
	}

	// 1. SVG / XML wrapper checking
	searchBufferSize := min(size, 1024)
	headerString := strings.ToLower(string(data[:searchBufferSize]))
	if strings.Contains(headerString, "<svg") {
		return img.Svg
	}

	// 2. Magic-number matching (checked before PNG since APNG is a PNG with an "acTL" chunk)
	switch {
	case bytes.HasPrefix(data, []byte("GIF8")):
		return img.Gif
	case bytes.HasPrefix(data, []byte("RIFF")) && size >= 12 && string(data[8:12]) == "WEBP":
		return img.Webp
	case bytes.Index(data, []byte("acTL")) != -1:
		return img.Apng
	case bytes.HasPrefix(data, []byte{0x89, 'P', 'N', 'G'}):
		return img.Png
	default:
		return img.Unknown
	}
}
