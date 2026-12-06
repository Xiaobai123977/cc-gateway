package textutil

import "unicode/utf8"

// Clip bounds text by UTF-8 bytes, preserving complete characters.
func Clip(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	const suffix = "..."
	if limit <= len(suffix) {
		return suffix[:max(0, limit)]
	}
	end := limit - len(suffix)
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end] + suffix
}
