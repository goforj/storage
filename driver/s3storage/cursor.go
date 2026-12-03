package s3storage

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/goforj/storage/storagecore"
)

var _ storagecore.CursorStorage = (*driver)(nil)

// ListCursorPage fetches one S3 response for immediate children of p. S3 counts
// directory prefixes and marker objects against its page size.
func (d *driver) ListCursorPage(ctx context.Context, p, cursor string, limit int) (storagecore.CursorPage, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return storagecore.CursorPage{}, err
	}
	if limit < 1 || limit > 1000 {
		return storagecore.CursorPage{}, fmt.Errorf("%w: S3 cursor page limit must be between 1 and 1000", storagecore.ErrForbidden)
	}
	prefix, err := d.key(p)
	if err != nil {
		return storagecore.CursorPage{}, err
	}
	if prefix != "" {
		prefix += "/"
	}
	input := &s3.ListObjectsV2Input{
		Bucket:       aws.String(d.bucket),
		Prefix:       aws.String(prefix),
		Delimiter:    aws.String("/"),
		MaxKeys:      aws.Int32(int32(limit)),
		EncodingType: types.EncodingTypeUrl,
	}
	if cursor != "" {
		input.ContinuationToken = aws.String(cursor)
	}
	out, err := d.client.ListObjectsV2(ctx, input)
	if err != nil {
		return storagecore.CursorPage{}, wrapError(err)
	}
	if err := ctx.Err(); err != nil {
		return storagecore.CursorPage{}, err
	}
	if len(out.Contents)+len(out.CommonPrefixes) > limit {
		return storagecore.CursorPage{}, fmt.Errorf("storage: S3 returned more items than the cursor page limit")
	}
	var next string
	if aws.ToBool(out.IsTruncated) {
		next = aws.ToString(out.NextContinuationToken)
		if next == "" || next == cursor {
			return storagecore.CursorPage{}, fmt.Errorf("storage: S3 cursor listing did not advance")
		}
	}

	entries := make([]storagecore.Entry, 0, len(out.CommonPrefixes)+len(out.Contents))
	encoded := out.EncodingType == types.EncodingTypeUrl
	for _, prefixEntry := range out.CommonPrefixes {
		entry, err := d.cursorEntry(prefix, aws.ToString(prefixEntry.Prefix), 0, true, encoded)
		if err != nil {
			return storagecore.CursorPage{}, err
		}
		entries = append(entries, entry)
	}
	for _, obj := range out.Contents {
		entry, err := d.cursorEntry(prefix, aws.ToString(obj.Key), aws.ToInt64(obj.Size), false, encoded)
		if err != nil {
			return storagecore.CursorPage{}, err
		}
		if entry.Path != "" {
			entries = append(entries, entry)
		}
	}
	slices.SortStableFunc(entries, func(a, b storagecore.Entry) int {
		return strings.Compare(a.Path, b.Path)
	})
	return storagecore.CursorPage{Entries: entries, NextCursor: next}, nil
}

// cursorEntry rejects provider entries that cannot round-trip within the requested directory.
// The directory's own marker consumes a provider slot without adding a child.
func (d *driver) cursorEntry(prefix, key string, size int64, directory, encoded bool) (storagecore.Entry, error) {
	if encoded {
		decoded, err := url.PathUnescape(key)
		if err != nil {
			return storagecore.Entry{}, fmt.Errorf("storage: decode S3 listing key: %w", err)
		}
		key = decoded
	}
	if !directory && prefix != "" && key == prefix {
		return storagecore.Entry{}, nil
	}
	rawChild, matches := strings.CutPrefix(key, prefix)
	child, hasSlash := strings.CutSuffix(rawChild, "/")
	if !matches || hasSlash != directory || child == "" || strings.Contains(child, "/") {
		return storagecore.Entry{}, fmt.Errorf("%w: S3 listing key %q is not an immediate child", storagecore.ErrUnsupported, key)
	}
	logical := d.stripPrefix(prefix + child)
	if err := storagecore.ValidateEntryPath(logical); err != nil {
		return storagecore.Entry{}, err
	}
	return storagecore.Entry{Path: logical, Size: size, IsDir: directory}, nil
}
