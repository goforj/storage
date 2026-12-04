package s3storage

import (
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/goforj/storage/storagecore"
)

const (
	maxSingleCopySize int64 = 5 << 30
	preferredCopyPart int64 = 512 << 20
)

type multipartCopyAPI interface {
	multipartControl
	UploadPartCopy(context.Context, *s3.UploadPartCopyInput, ...func(*s3.Options)) (*s3.UploadPartCopyOutput, error)
	GetObjectTagging(context.Context, *s3.GetObjectTaggingInput, ...func(*s3.Options)) (*s3.GetObjectTaggingOutput, error)
}

// moveRevision fingerprints the fields returned by HEAD that can change independently of the ETag.
func moveRevision(source *s3.HeadObjectOutput) string {
	digest := sha256.New()
	fmt.Fprintf(digest, "%q %q %q %d %q %q %q %q %q %q %q",
		aws.ToString(source.ETag), aws.ToString(source.VersionId), aws.ToTime(source.LastModified).UTC().Format(time.RFC3339Nano),
		aws.ToInt64(source.ContentLength), aws.ToString(source.ContentType), aws.ToString(source.ContentEncoding),
		aws.ToString(source.ContentDisposition), aws.ToString(source.ContentLanguage), aws.ToString(source.CacheControl),
		aws.ToTime(source.Expires).UTC().Format(time.RFC3339Nano), aws.ToString(source.WebsiteRedirectLocation))
	for _, key := range slices.Sorted(maps.Keys(source.Metadata)) {
		fmt.Fprintf(digest, " %q=%q", key, source.Metadata[key])
	}
	return fmt.Sprintf("%x", digest.Sum(nil))
}

// copyMultipart copies byte ranges entirely at the provider and publishes only the completed object.
func (d *driver) copyMultipart(ctx context.Context, src, dst string, source *s3.HeadObjectOutput) (err error) {
	size := aws.ToInt64(source.ContentLength)
	if size > maxSingleCopySize*streamMaxParts {
		return fmt.Errorf("%w: S3 object exceeds the multipart copy limit", storagecore.ErrUnsupported)
	}
	client, ok := d.client.(multipartCopyAPI)
	if !ok {
		return fmt.Errorf("%w: S3 provider lacks multipart copy support", storagecore.ErrUnsupported)
	}

	bucket, sourceKey, destination := aws.String(d.bucket), aws.String(src), aws.String(dst)
	tagResult, err := client.GetObjectTagging(ctx, &s3.GetObjectTaggingInput{
		Bucket: bucket, Key: sourceKey, VersionId: source.VersionId,
	})
	if err != nil {
		return wrapError(err)
	}
	if tagResult == nil {
		return fmt.Errorf("storage: S3 did not return source tags")
	}
	tags := url.Values{}
	for _, tag := range tagResult.TagSet {
		tags.Set(aws.ToString(tag.Key), aws.ToString(tag.Value))
	}

	start := &s3.CreateMultipartUploadInput{
		Bucket: bucket, Key: destination,
		ContentType: source.ContentType, ContentEncoding: source.ContentEncoding,
		ContentDisposition: source.ContentDisposition, ContentLanguage: source.ContentLanguage,
		CacheControl: source.CacheControl, Expires: source.Expires, Metadata: source.Metadata,
		WebsiteRedirectLocation: source.WebsiteRedirectLocation,
	}
	if len(tags) > 0 {
		start.Tagging = aws.String(tags.Encode())
	}
	upload, err := client.CreateMultipartUpload(ctx, start)
	if err != nil {
		return wrapError(err)
	}
	if upload == nil || aws.ToString(upload.UploadId) == "" {
		return fmt.Errorf("storage: S3 did not return a multipart copy upload ID")
	}
	defer func() {
		err = abortFailedMultipart(ctx, client, bucket, destination, upload.UploadId, err)
	}()

	copyFrom := copySource(d.bucket, src)
	if version := aws.ToString(source.VersionId); version != "" {
		copyFrom += "?versionId=" + url.QueryEscape(version)
	}

	partSize := max(preferredCopyPart, (size+streamMaxParts-1)/streamMaxParts)
	parts := make([]types.CompletedPart, 0, (size+partSize-1)/partSize)
	for offset := int64(0); offset < size; offset += partSize {
		if err := ctx.Err(); err != nil {
			return err
		}
		end := min(offset+partSize, size) - 1
		number := aws.Int32(int32(len(parts) + 1))
		part, err := client.UploadPartCopy(ctx, &s3.UploadPartCopyInput{
			Bucket: bucket, Key: destination, UploadId: upload.UploadId, PartNumber: number,
			CopySource: aws.String(copyFrom), CopySourceIfMatch: source.ETag,
			CopySourceRange: aws.String(fmt.Sprintf("bytes=%d-%d", offset, end)),
		})
		if err != nil {
			return wrapError(err)
		}
		if part == nil || part.CopyPartResult == nil || aws.ToString(part.CopyPartResult.ETag) == "" {
			return fmt.Errorf("storage: S3 did not return an ETag for copied part %d", *number)
		}
		result := part.CopyPartResult
		parts = append(parts, types.CompletedPart{
			PartNumber: number, ETag: result.ETag,
			ChecksumCRC32: result.ChecksumCRC32, ChecksumCRC32C: result.ChecksumCRC32C,
			ChecksumCRC64NVME: result.ChecksumCRC64NVME, ChecksumMD5: result.ChecksumMD5,
			ChecksumSHA1: result.ChecksumSHA1, ChecksumSHA256: result.ChecksumSHA256,
			ChecksumSHA512: result.ChecksumSHA512, ChecksumXXHASH128: result.ChecksumXXHASH128,
			ChecksumXXHASH3: result.ChecksumXXHASH3, ChecksumXXHASH64: result.ChecksumXXHASH64,
		})
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err = client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket: bucket, Key: destination, UploadId: upload.UploadId,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: parts},
	})
	return wrapError(err)
}
