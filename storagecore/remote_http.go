package storagecore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
)

// RemoteTokenSource fetches a bearer token for one request.
type RemoteTokenSource func(context.Context) (string, error)

// RemoteHTTP sends provider requests and limits where credentials can be sent.
type RemoteHTTP struct {
	base      *url.URL
	authorize func(*http.Request) error
	client    http.Client
}

// NewRemoteHTTP requires HTTPS for remote endpoints and allows HTTP for local fixtures.
func NewRemoteHTTP(endpoint string, authorize func(*http.Request) error, allowDownloadRedirect bool) (*RemoteHTTP, error) {
	base, err := url.Parse(endpoint)
	if err != nil || !safeRemoteURL(base) || base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		return nil, fmt.Errorf("%w: remote endpoint must be HTTPS or loopback HTTP", ErrForbidden)
	}
	return &RemoteHTTP{
		base: base, authorize: authorize,
		client: http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 || !safeRemoteURL(req.URL) || req.URL.User != nil ||
				(via[0].URL.Scheme == "https" && req.URL.Scheme != "https") ||
				(via[0].Method != http.MethodGet && via[0].Method != http.MethodHead) {
				return http.ErrUseLastResponse
			}
			if sameOrigin(base, req.URL) {
				if !withinRemoteEndpoint(base, req.URL) {
					return http.ErrUseLastResponse
				}
			} else {
				if !allowDownloadRedirect {
					return http.ErrUseLastResponse
				}
				req.Header.Del("Authorization")
				req.Header.Del("Cookie")
				req.Header.Del("Referer")
			}
			return nil
		}},
	}, nil
}

// safeRemoteURL confines cleartext HTTP to local development endpoints.
func safeRemoteURL(u *url.URL) bool {
	if u == nil || u.Hostname() == "" {
		return false
	}
	host := u.Hostname()
	return u.Scheme == "https" || (u.Scheme == "http" &&
		(strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()))
}

// withinRemoteEndpoint keeps same-origin redirects inside the configured mount path.
func withinRemoteEndpoint(base, target *url.URL) bool {
	if strings.ContainsAny(target.Path, "\\\x00") {
		return false
	}
	root := strings.TrimSuffix(path.Clean("/"+strings.TrimPrefix(base.Path, "/")), "/")
	candidate := path.Clean("/" + strings.TrimPrefix(target.Path, "/"))
	return candidate == root || strings.HasPrefix(candidate, root+"/")
}

// sameOrigin compares the authority before forwarding credentials.
func sameOrigin(a, b *url.URL) bool {
	return a.Scheme == b.Scheme && strings.EqualFold(a.Host, b.Host)
}

// RemoteBearer authenticates requests using caller-managed credentials.
func RemoteBearer(source *RemoteTokenSource) func(*http.Request) error {
	return func(req *http.Request) error {
		token, err := (*source)(req.Context())
		if err != nil {
			return err
		}
		if token == "" || strings.ContainsAny(token, " \t\r\n") {
			return fmt.Errorf("%w: invalid remote access token", ErrForbidden)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		return nil
	}
}

// URL returns an absolute URL under the configured endpoint for escaped relative paths.
func (c *RemoteHTTP) URL(name string) string {
	return strings.TrimRight(c.base.String(), "/") + "/" + strings.TrimLeft(name, "/")
}

// Request issues an authenticated request and returns an owned success body.
func (c *RemoteHTTP) Request(ctx context.Context, method, target string, body io.Reader, headers http.Header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil || !sameOrigin(c.base, req.URL) || req.URL.User != nil || !withinRemoteEndpoint(c.base, req.URL) {
		return nil, fmt.Errorf("%w: invalid or out-of-scope provider request", ErrForbidden)
	}
	for key, values := range headers {
		req.Header[key] = values
	}
	if err := c.authorize(req); err != nil {
		return nil, err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		var targetErr *url.Error
		if errors.As(err, &targetErr) {
			return nil, fmt.Errorf("storage: %s remote request: %w", method, targetErr.Err)
		}
		return nil, err
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}
	resp.Body.Close()
	var kind error
	switch resp.StatusCode {
	case http.StatusNotFound, http.StatusGone:
		kind = ErrNotFound
	case http.StatusUnauthorized, http.StatusForbidden:
		kind = ErrForbidden
	case http.StatusConflict, http.StatusPreconditionFailed, http.StatusLocked:
		kind = ErrConflict
	case http.StatusMethodNotAllowed, http.StatusNotImplemented:
		kind = ErrUnsupported
	default:
		return nil, fmt.Errorf("storage: %s remote request returned HTTP %d", method, resp.StatusCode)
	}
	return nil, fmt.Errorf("%w: %s remote request returned HTTP %d", kind, method, resp.StatusCode)
}
