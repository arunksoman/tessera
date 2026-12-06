// Package redact hides passwords in free text, such as connection strings and errors. It uses
// only the standard library, so the SQL lexer and plugins can share it with the log handler.
package redact

import "regexp"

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
	s = urlPassword.ReplaceAllString(s, "${1}"+Hidden+"@")
	return kvPassword.ReplaceAllString(s, "${1}${2}"+Hidden)
}

// Has reports whether s holds a password that Text would hide.
func Has(s string) bool { return urlPassword.MatchString(s) || kvPassword.MatchString(s) }
