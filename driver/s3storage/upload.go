package s3storage

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/goforj/storage/storagecore"
)

const (
	streamProbeSize = 64 << 10
	streamPartSize  = 16 << 20
	streamMaxParts  = 10_000
)

type multipartControl interface {
	CreateMultipartUpload(context.Context, *s3.CreateMultipartUploadInput, ...func(*s3.Options)) (*s3.CreateMultipartUploadOutput, error)
	CompleteMultipartUpload(context.Context, *s3.CompleteMultipartUploadInput, ...func(*s3.Options)) (*s3.CompleteMultipartUploadOutput, error)
	AbortMultipartUpload(context.Context, *s3.AbortMultipartUploadInput, ...func(*s3.Options)) (*s3.AbortMultipartUploadOutput, error)
}

type multipartAPI interface {
	multipartControl
	UploadPart(context.Context, *s3.UploadPartInput, ...func(*s3.Options)) (*s3.UploadPartOutput, error)
}

// WriteStream replaces a logical file using one bounded buffer, even for a reader of unknown size.
func (d *driver) WriteStream(ctx context.Context, p string, src io.Reader) error {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	if src == nil {
		return fmt.Errorf("%w: an upload reader is required", storagecore.ErrForbidden)
	}
	key, err := d.fileKey(p)
	if err != nil {
		return err
	}
	src = objectContextReader{ctx: ctx, reader: src}
	part, eof, err := firstUploadPart(src)
	if err != nil {
		return err
	}
	if eof {
		_, err := d.client.PutObject(ctx, &s3.PutObjectInput{
			Bucket: aws.String(d.bucket), Key: aws.String(key),
			Body: bytes.NewReader(part), ContentLength: aws.Int64(int64(len(part))),
		})
		return wrapError(err)
	}
	client, ok := d.client.(multipartAPI)
	if !ok {
		return storagecore.ErrUnsupported
	}
	return uploadParts(ctx, client, d.bucket, key, src, part)
}

// firstUploadPart uses a small buffer for ordinary files and allocates a multipart buffer only as needed.
func firstUploadPart(src io.Reader) ([]byte, bool, error) {
	probe := make([]byte, streamProbeSize)
	n, eof, err := readUploadPart(src, probe)
	if err != nil || eof {
		return probe[:n], eof, err
	}
	part := make([]byte, streamPartSize)
	copy(part, probe)
	remaining, eof, err := readUploadPart(src, part[n:])
	return part[:n+remaining], eof, err
}

// uploadParts commits only after the source reaches EOF and aborts unfinished uploads on failure.
func uploadParts(ctx context.Context, client multipartAPI, bucket, key string, src io.Reader, buf []byte) (err error) {
	bucketName, objectKey := aws.String(bucket), aws.String(key)
	start, err := client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{
		Bucket: bucketName, Key: objectKey, ChecksumAlgorithm: types.ChecksumAlgorithmCrc32,
	})
	if err != nil {
		return wrapError(err)
	}
	if start == nil || aws.ToString(start.UploadId) == "" {
		return fmt.Errorf("storage: S3 did not return a multipart upload ID")
	}
	uploadID := start.UploadId
	defer func() {
		err = abortFailedMultipart(ctx, client, bucketName, objectKey, uploadID, err)
	}()

	parts := make([]types.CompletedPart, 0)
	n, eof := len(buf), false
	for n > 0 {
		if len(parts) == streamMaxParts {
			return fmt.Errorf("%w: S3 stream exceeds %d MiB", storagecore.ErrForbidden, streamPartSize*streamMaxParts>>20)
		}
		partNumber := aws.Int32(int32(len(parts) + 1))
		part, uploadErr := client.UploadPart(ctx, &s3.UploadPartInput{
			Bucket: bucketName, Key: objectKey, UploadId: uploadID, PartNumber: partNumber,
			Body: bytes.NewReader(buf[:n]), ContentLength: aws.Int64(int64(n)),
			ChecksumAlgorithm: types.ChecksumAlgorithmCrc32,
		})
		if uploadErr != nil {
			return wrapError(uploadErr)
		}
		if part == nil || aws.ToString(part.ETag) == "" {
			return fmt.Errorf("storage: S3 did not return an ETag for part %d", *partNumber)
		}
		parts = append(parts, types.CompletedPart{
			ETag: part.ETag, PartNumber: partNumber, ChecksumCRC32: part.ChecksumCRC32,
		})
		if eof {
			break
		}
		n, eof, err = readUploadPart(src, buf)
		if err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err = client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket: bucketName, Key: objectKey, UploadId: uploadID,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: parts},
	})
	return wrapError(err)
}

// abortFailedMultipart releases uncommitted parts even if the request was canceled.
func abortFailedMultipart(ctx context.Context, client multipartControl, bucket, key, uploadID *string, err error) error {
	if err == nil {
		return nil
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, abortErr := client.AbortMultipartUpload(cleanupCtx, &s3.AbortMultipartUploadInput{
		Bucket: bucket, Key: key, UploadId: uploadID,
	})
	if abortErr != nil {
		return joinCleanup(err, fmt.Errorf("storage: abort S3 multipart upload: %w", wrapError(abortErr)))
	}
	return err
}

// readUploadPart fills one part and preserves a source error even when it arrives with a full part.
func readUploadPart(src io.Reader, buf []byte) (n int, eof bool, err error) {
	emptyReads := 0
	for n < len(buf) {
		count, err := src.Read(buf[n:])
		n += count
		switch {
		case err == io.EOF:
			return n, true, nil
		case err != nil:
			return n, false, err
		case count > 0:
			emptyReads = 0
		default:
			emptyReads++
			if emptyReads == 100 {
				return n, false, io.ErrNoProgress
			}
		}
	}
	return n, false, nil
}

// fileKey resolves a logical file path and rejects the disk root.
func (d *driver) fileKey(p string) (string, error) {
	normalized, err := storagecore.NormalizePath(p)
	if err != nil {
		return "", err
	}
	if normalized == "" {
		return "", fmt.Errorf("%w: a file path is required", storagecore.ErrForbidden)
	}
	return storagecore.JoinPrefix(d.prefix, normalized), nil
}
