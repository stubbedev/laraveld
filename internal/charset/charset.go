// Package charset checks which characters a text is made of.
package charset

import "strings"

// Only reports whether text is not empty and allowed holds for each of its
// characters.
func Only(text string, allowed func(rune) bool) bool {
	return text != "" && !strings.ContainsFunc(text, func(char rune) bool { return !allowed(char) })
}

// Alphanumeric reports whether char is an ASCII letter or digit.
func Alphanumeric(char rune) bool {
	return 'a' <= char && char <= 'z' || 'A' <= char && char <= 'Z' || '0' <= char && char <= '9'
}

// Word reports whether char is an ASCII letter, digit or underscore.
func Word(char rune) bool { return Alphanumeric(char) || char == '_' }
