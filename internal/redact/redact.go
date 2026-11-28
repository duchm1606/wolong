// Package redact masks credentials in text that crosses a trust boundary: a
// seat's curated activity line, the excerpt a blocked escalation carries, a tail
// line. It is one rule set shared by the runner, Core and the view, so a secret
// a seat printed is masked the same way wherever it is written or shown. It
// knows no vendor: it matches shapes (an assignment to a secret-looking name, a
// bearer credential, a key-like token), never a particular service.
package redact

import "regexp"

var (
	// bearerToken masks the credential of an Authorization-style header value.
	bearerToken = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{8,}`)
	// secretAssignment masks the value assigned to a secret-looking name
	// (API_KEY=..., "password": "...", token: ...).
	secretAssignment = regexp.MustCompile(`(?i)\b([A-Za-z0-9_.-]*(?:token|secret|passw(?:or)?d|api[_-]?key|authorization|credential)[A-Za-z0-9_.-]*)(["']?\s*[=:]\s*)("[^"]*"|'[^']*'|\S+)`)
	// keyLikeToken masks a free-standing token shaped like a provider key.
	keyLikeToken = regexp.MustCompile(`\b(?:sk|pk|rk|ghp|gho|ghs|ghu|xox[a-z])[-_][A-Za-z0-9_-]{12,}|\b(?:sk|pk|ghp|gho)[A-Za-z0-9]{20,}`)
	// privateKeyBlock masks an inline PEM private key.
	privateKeyBlock = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`)
)

// Marker replaces what was masked.
const Marker = "[redacted]"

// Secrets returns s with every credential-shaped substring masked.
func Secrets(s string) string {
	s = privateKeyBlock.ReplaceAllString(s, Marker)
	s = bearerToken.ReplaceAllString(s, "$1 "+Marker)
	s = secretAssignment.ReplaceAllString(s, "$1$2"+Marker)
	s = keyLikeToken.ReplaceAllString(s, Marker)
	return s
}
