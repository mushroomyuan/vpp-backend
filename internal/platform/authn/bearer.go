package authn

import "strings"

// BearerToken strips the "Bearer " scheme prefix from an Authorization value,
// returning the raw token. Empty input or a non-bearer scheme yields "".
func BearerToken(value string) string {
	const prefix = "Bearer "
	if len(value) >= len(prefix) && strings.EqualFold(value[:len(prefix)], prefix) {
		return strings.TrimSpace(value[len(prefix):])
	}
	return ""
}
