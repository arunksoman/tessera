// Package redact hides passwords in free text, such as connection strings and errors. It uses
// only the standard library, so the SQL lexer and plugins can share it with the log handler.
package redact

import (
	"regexp"
	"strings"
)

// Hidden replaces a hidden value.
const Hidden = "[redacted]"

var (
	// urlPassword is the password in scheme://user:password@host.
	urlPassword = regexp.MustCompile(`(://[^:/@\s]*:)[^@\s]*@`)
	// kvPassword is password=value in a DSN or an error that quotes one. The key may end in a
	// secret word, as SOURCE_PASSWORD does, so it does not start at a word boundary.
	kvPassword = regexp.MustCompile(`(?i)([a-z0-9_]*(?:password|passwd|pwd|secret|token))(\s*=\s*)('[^']*'|"[^"]*"|[^\s"'&;]+)`)
)

// Text hides passwords in connection URLs and key=value strings.
func Text(s string) string {
	if mayHaveURL(s) {
		s = urlPassword.ReplaceAllString(s, "${1}"+Hidden+"@")
	}
	if mayHaveKV(s) {
		s = kvPassword.ReplaceAllString(s, "${1}${2}"+Hidden)
	}
	return s
}

// Has reports whether s holds a password that Text would hide.
func Has(s string) bool {
	return mayHaveURL(s) && urlPassword.MatchString(s) || mayHaveKV(s) && kvPassword.MatchString(s)
}

// The patterns cannot match without these, and the lexer asks about every string literal, so
// checking first keeps redaction cheap.
func mayHaveURL(s string) bool { return strings.Contains(s, "://") }
func mayHaveKV(s string) bool  { return strings.IndexByte(s, '=') >= 0 }
