package discovery

import (
	"crypto/sha256"
	"fmt"
	"strings"
)

// DedupHash returns a stable SHA-256 hex string for (company, title).
// Input is lowercased and trimmed before hashing so minor casing differences
// don't produce duplicate leads.
func DedupHash(company, title string) string {
	key := strings.ToLower(strings.TrimSpace(company)) + "|" + strings.ToLower(strings.TrimSpace(title))
	sum := sha256.Sum256([]byte(key))
	return fmt.Sprintf("%x", sum)
}
