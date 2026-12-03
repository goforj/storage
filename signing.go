package storage

import (
	"context"
	"time"

	"github.com/goforj/storage/storagecore"
)

// SignedRequest describes a temporary HTTP request.
// @group GoDoc
type SignedRequest = storagecore.SignedRequest

// RequestSigner signs temporary download and upload requests on supporting disks.
// @group GoDoc
type RequestSigner = storagecore.RequestSigner

// SignDownload signs a request that reads a file. The driver determines the allowed lifetime.
// @group GoDoc
func SignDownload(ctx context.Context, disk Storage, path string, ttl time.Duration) (SignedRequest, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return SignedRequest{}, err
	}
	signer, ok := disk.(RequestSigner)
	if !ok {
		return SignedRequest{}, ErrUnsupported
	}
	return signer.SignDownload(ctx, path, ttl)
}

// SignUpload signs a request that writes or replaces a file. The driver determines the allowed lifetime.
// @group GoDoc
func SignUpload(ctx context.Context, disk Storage, path string, ttl time.Duration) (SignedRequest, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return SignedRequest{}, err
	}
	signer, ok := disk.(RequestSigner)
	if !ok {
		return SignedRequest{}, ErrUnsupported
	}
	return signer.SignUpload(ctx, path, ttl)
}
