package storagecore

import (
	"context"
	"net/http"
	"time"
)

// SignedRequest describes a temporary HTTP request. Send it with the returned method and headers.
type SignedRequest struct {
	URL    string
	Method string
	Header http.Header
}

// RequestSigner signs logical file paths for clients that access the backend directly.
type RequestSigner interface {
	SignDownload(ctx context.Context, path string, ttl time.Duration) (SignedRequest, error)
	SignUpload(ctx context.Context, path string, ttl time.Duration) (SignedRequest, error)
}
