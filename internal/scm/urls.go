package scm

import (
	"net/url"
	"strings"
)

// credentialQueryParams names query parameters whose values are secrets.
// Repository URLs and manually supplied SCM links are stored as supplied, so
// an API response must drop these names before echoing a stored URL.
var credentialQueryParams = map[string]struct{}{
	"access_token":         {},
	"api_key":              {},
	"apikey":               {},
	"authorization":        {},
	"client_secret":        {},
	"key":                  {},
	"password":             {},
	"private_token":        {},
	"refresh_token":        {},
	"sig":                  {},
	"signature":            {},
	"token":                {},
	"x-amz-credential":     {},
	"x-amz-security-token": {},
	"x-amz-signature":      {},
}

// SanitizeLinkURL returns a stored SCM link URL that is safe to expose in an
// API response. Embedded userinfo and credential-bearing query parameters are
// removed. URLs that cannot be parsed as absolute HTTP(S) URLs are omitted by
// returning an empty string.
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
	// Fragments are client-side and may carry OAuth-style token material.
	parsed.Fragment = ""
	if parsed.RawQuery != "" {
		parsed.RawQuery = sanitizedQuery(parsed.RawQuery)
	}
	return parsed.String()
}

// sanitizedQuery drops credential-bearing pairs while leaving the remaining
// parameters in their original encoding and order.
func sanitizedQuery(rawQuery string) string {
	pairs := strings.Split(rawQuery, "&")
	kept := pairs[:0]
	for _, pair := range pairs {
		if pair == "" {
			continue
		}
		name, _, _ := strings.Cut(pair, "=")
		decoded, err := url.QueryUnescape(name)
		if err != nil {
			decoded = name
		}
		if _, secret := credentialQueryParams[strings.ToLower(decoded)]; secret {
			continue
		}
		kept = append(kept, pair)
	}
	return strings.Join(kept, "&")
}
