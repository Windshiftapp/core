package scm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"windshift/internal/utils"
)

// baseProvider holds shared HTTP plumbing for SCM providers.
type baseProvider struct {
	httpClient          *http.Client
	setAuthHeader       func(req *http.Request)
	handleErrorResponse func(resp *http.Response) error
}

// HTTPClientPool owns credential-free HTTP plumbing shared by short-lived
// providers. The owning service closes idle connections after draining its work.
type HTTPClientPool struct {
	client *http.Client
}

func NewHTTPClientPool() *HTTPClientPool {
	return &HTTPClientPool{client: newSCMHTTPClient(30 * time.Second)}
}

func (p *HTTPClientPool) CloseIdleConnections() {
	p.client.CloseIdleConnections()
}

// Do runs a request through the shared credential-free SCM transport. The
// caller owns the response body. It is used by provisioning flows that talk
// to provider REST endpoints before a provider instance exists.
func (p *HTTPClientPool) Do(req *http.Request) (*http.Response, error) {
	// #nosec G704 -- callers build provider URLs from configured SCM hosts, and
	// the pooled transport enforces the shared SSRF policy.
	return p.client.Do(req)
}

func clientPoolOrNew(pools []*HTTPClientPool) *HTTPClientPool {
	if len(pools) > 0 && pools[0] != nil {
		return pools[0]
	}
	return NewHTTPClientPool()
}

func (cfg ProviderConfig) httpClient() *http.Client {
	if cfg.HTTPClientPool != nil {
		return cfg.HTTPClientPool.client
	}
	return newSCMHTTPClient(30 * time.Second)
}

// newSCMHTTPClient preserves default redirect handling and the shared TLS,
// proxy and post-resolution SSRF policy for every new connection.
func newSCMHTTPClient(timeout time.Duration) *http.Client {
	transport := utils.NewSSRFSafeTransport(timeout)
	transport.MaxConnsPerHost = 16
	transport.MaxIdleConnsPerHost = 8
	transport.MaxIdleConns = 100
	return &http.Client{
		Timeout:   timeout,
		Transport: transport,
	}
}

// doJSON performs an authenticated HTTP request and decodes the JSON response into result.
// It handles request creation, auth headers, status checking, and response body closing.
// expectedStatus is the HTTP status code that indicates success (e.g., http.StatusOK).
func (b *baseProvider) doJSON(ctx context.Context, method, reqURL string,
	body io.Reader, expectedStatus int, result any) error {

	_, err := b.doJSONWithHeaders(ctx, method, reqURL, body, expectedStatus, result)
	return err
}

// doJSONWithHeaders is doJSON plus the response headers. Paginated endpoints use
// the Link header because providers cap page sizes below the requested limit.
func (b *baseProvider) doJSONWithHeaders(ctx context.Context, method, reqURL string,
	body io.Reader, expectedStatus int, result any) (http.Header, error) {

	req, err := http.NewRequestWithContext(ctx, method, reqURL, body)
	if err != nil {
		return nil, err
	}
	b.setAuthHeader(req)

	if body != nil && body != http.NoBody {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := b.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != expectedStatus {
		return nil, b.handleErrorResponse(resp)
	}

	if result != nil {
		if err := json.NewDecoder(resp.Body).Decode(result); err != nil {
			return nil, err
		}
	}
	return resp.Header, nil
}

// totalCount reads the provider's total row count for the collection.
func totalCount(header http.Header) (int, bool) {
	value := strings.TrimSpace(header.Get("X-Total-Count"))
	if value == "" {
		return 0, false
	}
	total, err := strconv.Atoi(value)
	if err != nil || total < 0 {
		return 0, false
	}
	return total, true
}

// hasMorePages prefers the Link header, then X-Total-Count (Forgejo emits the
// count without a Link header for labels and milestones), then a full page.
// An empty page is terminal: a concurrent insert can make the total count exceed
// the pages actually returned, and continuing would issue GETs forever. When
// that happens the read is incomplete, so it fails as retryable instead of
// silently returning part of the collection.
func hasMorePages(header http.Header, accumulated, pageRows, requestedLimit int) (bool, error) {
	if pageRows == 0 {
		if total, ok := totalCount(header); ok && accumulated < total {
			return false, fmt.Errorf("%w: empty page after %d of %d rows", ErrPaginationInconsistent, accumulated, total)
		}
		return false, nil
	}
	if next, hasLink := paginationNext(header); hasLink {
		return next, nil
	}
	if total, ok := totalCount(header); ok {
		return accumulated < total, nil
	}
	return pageRows == requestedLimit, nil
}

// paginationNext reports whether the response announced a next page. hasLink
// distinguishes "no Link header at all" (fall back to a full-page check) from a
// Link header that only carries prev/first/last.
func paginationNext(header http.Header) (next, hasLink bool) {
	for _, value := range header.Values("Link") {
		hasLink = true
		for _, part := range strings.Split(value, ",") {
			if strings.Contains(part, `rel="next"`) {
				return true, true
			}
		}
	}
	return false, hasLink
}

// repoCommentsPageHasNext reports whether a repository comment feed has more
// rows. It compares the total with page*pageRows rather than a caller-tracked
// accumulation because providers cap page sizes below the requested limit; a
// short final page can cost one extra request but never drops rows. An empty
// page is terminal: comments written during the sweep are read by the next run
// from its run-start checkpoint.
func repoCommentsPageHasNext(header http.Header, page, pageRows, requestedLimit int) bool {
	if pageRows == 0 {
		return false
	}
	if next, hasLink := paginationNext(header); hasLink {
		return next
	}
	if total, ok := totalCount(header); ok {
		return page*pageRows < total
	}
	return pageRows == requestedLimit
}

// issueNumberFromURL extracts the issue number from a provider issue URL such
// as https://host/owner/repo/issues/123. Repository comment feeds identify the
// issue only by URL.
func issueNumberFromURL(raw string) (int, bool) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return 0, false
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if len(parts) < 2 || parts[len(parts)-2] != "issues" {
		return 0, false
	}
	number, err := strconv.Atoi(parts[len(parts)-1])
	if err != nil || number <= 0 {
		return 0, false
	}
	return number, true
}
