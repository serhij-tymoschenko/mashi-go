package helpers

import (
	"regexp"
	"strings"
)

var (
	bodyColorRegex = regexp.MustCompile(`(?i)#00ff00|#0f0\b|\blime\b|rgb\s*\(\s*0\s*,\s*255\s*,\s*0\s*\)`)
	eyesColorRegex = regexp.MustCompile(`(?i)#ffff00|#ff0\b|\byellow\b|rgb\s*\(\s*255\s*,\s*255\s*,\s*0\s*\)`)
	hairColorRegex = regexp.MustCompile(`(?i)#0000ff|#00f\b|\bblue\b|rgb\s*\(\s*0\s*,\s*0\s*,\s*255\s*\)`)
)

func ReplaceColors(data []byte, body, eyes, hair string) []byte {
	svg := string(data)
	svg = bodyColorRegex.ReplaceAllString(svg, body)
	svg = eyesColorRegex.ReplaceAllString(svg, eyes)
	svg = hairColorRegex.ReplaceAllString(svg, hair)
	svg = strings.ReplaceAll(strings.TrimSpace(svg), "\n", "")
	return []byte(svg)
}
