package s3storage

import (
	"context"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/goforj/storage/storagecore"
)

// SignDownload signs a GET request within the disk's logical prefix.
func (d *driver) SignDownload(ctx context.Context, p string, ttl time.Duration) (storagecore.SignedRequest, error) {
	ctx = normalizeContext(ctx)
	key, err := d.signingKey(ctx, p, ttl)
	if err != nil {
		return storagecore.SignedRequest{}, err
	}
	request, err := d.presign.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(d.bucket), Key: aws.String(key),
	}, s3.WithPresignExpires(ttl))
	if err != nil {
		return storagecore.SignedRequest{}, wrapError(err)
	}
	return signedRequest(request), nil
}

// SignUpload signs a PUT request that can replace an object within the disk's logical prefix.
func (d *driver) SignUpload(ctx context.Context, p string, ttl time.Duration) (storagecore.SignedRequest, error) {
	ctx = normalizeContext(ctx)
	key, err := d.signingKey(ctx, p, ttl)
	if err != nil {
		return storagecore.SignedRequest{}, err
	}
	request, err := d.presign.PresignPutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(d.bucket), Key: aws.String(key),
	}, s3.WithPresignExpires(ttl))
	if err != nil {
		return storagecore.SignedRequest{}, wrapError(err)
	}
	return signedRequest(request), nil
}

// signingKey validates the lifetime and scopes the request to a logical file.
func (d *driver) signingKey(ctx context.Context, p string, ttl time.Duration) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if ttl < time.Second || ttl > 7*24*time.Hour || ttl%time.Second != 0 {
		return "", fmt.Errorf("%w: S3 signed request lifetime must be a whole number of seconds between 1 second and 7 days", storagecore.ErrForbidden)
	}
	return d.fileKey(p)
}

// signedRequest projects the SDK result onto the storage signing contract.
func signedRequest(request *v4.PresignedHTTPRequest) storagecore.SignedRequest {
	header := request.SignedHeader.Clone()
	// The HTTP client derives Host from the signed URL.
	header.Del("Host")
	return storagecore.SignedRequest{URL: request.URL, Method: request.Method, Header: header}
}
