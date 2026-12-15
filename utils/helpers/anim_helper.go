package helpers

import (
	"bytes"

	"mashi-go/data/models/img"
)

type ImageAnimationResult struct {
	IsAnimated bool
	Format     img.ImageType
}

// IsImageAnimated reports whether the image bytes look like an animated
// GIF, APNG or WebP. Format is img.Unknown when not animated.
func IsImageAnimated(data []byte) ImageAnimationResult {
	if len(data) < 12 {
		return ImageAnimationResult{IsAnimated: false, Format: img.Unknown}
	}

	switch {
	case isAnimatedGif(data):
		return ImageAnimationResult{IsAnimated: true, Format: img.Gif}
	case isApng(data):
		return ImageAnimationResult{IsAnimated: true, Format: img.Apng}
	case isAnimatedWebP(data):
		return ImageAnimationResult{IsAnimated: true, Format: img.Webp}
	}
	return ImageAnimationResult{IsAnimated: false, Format: img.Unknown}
}

// isAnimatedGif checks for a GIF87a / GIF89a header.
func isAnimatedGif(data []byte) bool {
	return bytes.HasPrefix(data, []byte("GIF87a")) ||
		bytes.HasPrefix(data, []byte("GIF89a"))
}

var pngHeader = []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}

// isApng scans the start of a PNG for the 'acTL' (Animation Control) chunk.
func isApng(data []byte) bool {
	if !bytes.HasPrefix(data, pngHeader) {
		return false
	}
	return containsAt(data, []byte("acTL"), 8, 4096)
}

// isAnimatedWebP scans the WebP RIFF container for an "ANIM" chunk.
func isAnimatedWebP(data []byte) bool {
	if len(data) < 12 {
		return false
	}
	if !bytes.Equal(data[0:4], []byte("RIFF")) || !bytes.Equal(data[8:12], []byte("WEBP")) {
		return false
	}
	return containsAt(data, []byte("ANIM"), 12, 2048)
}

// containsAt looks for sig starting at any index in [start, min(len-4, limit)).
func containsAt(data, sig []byte, start, limit int) bool {
	end := min(len(data)-4, limit)
	for i := start; i < end; i++ {
		if bytes.Equal(data[i:i+4], sig) {
			return true
		}
	}
	return false
}
