package apperr

import (
	"strings"
	"unicode/utf8"
)

// ValidText reports whether s can be stored in Postgres text/jsonb, which rejects U+0000
// and invalid UTF-8. Callers reject failures with ReasonInvalid.
func ValidText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}
