package scm

import (
	"net/url"
	"strings"
)

// SanitizeLinkURL returns a stored SCM link URL that is safe to expose in an
// API response. Repository and manually supplied link URLs are stored as
// supplied, so the query string and fragment are dropped: provider-specific
// parameters and signed URL components may carry credentials. Embedded
// userinfo is removed too. URLs that cannot be parsed as absolute HTTP(S) URLs
// are omitted by returning an empty string.
func SanitizeLinkURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
	default:
		return ""
	}
	if parsed.Hostname() == "" {
		return ""
	}

	parsed.User = nil
	parsed.RawQuery = ""
	parsed.ForceQuery = false
	parsed.Fragment = ""
	return parsed.String()
}
