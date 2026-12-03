package azureblobstorage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blockblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
	"github.com/goforj/storage/storagecore"
)

// objectKey preserves opaque keys without letting a key resolve to a container URL.
func (d *driver) objectKey(key string, allowEmpty bool) (string, error) {
	if strings.ContainsRune(key, 0) || (!allowEmpty && key == "") {
		return "", fmt.Errorf("%w: invalid Azure Blob key", storagecore.ErrForbidden)
	}
	if d.prefix == "" {
		if !allowEmpty && (key == "." || key == "..") {
			return "", fmt.Errorf("%w: Azure Blob cannot address key %q via the SDK", storagecore.ErrUnsupported, key)
		}
		return key, nil
	}
	return d.prefix + "/" + key, nil
}

// OpenObject downloads the chosen blob revision without buffering its contents.
func (d *driver) OpenObject(ctx context.Context, key string, opts storagecore.OpenObjectOptions) (*storagecore.ObjectReader, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	name, err := d.objectKey(key, false)
	if err != nil {
		return nil, err
	}
	client := d.container.NewBlobClient(name)
	if opts.Version != "" {
		client, err = client.WithVersionID(opts.Version)
		if err != nil {
			return nil, err
		}
	}
	// Blob content encoding is metadata. Keep the stored bytes intact during reads and copies.
	ctx = policy.WithHTTPHeader(ctx, http.Header{"Accept-Encoding": {"identity"}})
	result, err := client.DownloadStream(ctx, &blob.DownloadStreamOptions{AccessConditions: ifMatch(opts.IfMatch)})
	if err != nil {
		return nil, wrapError(err)
	}
	info := objectInfo(key, result.ContentLength, result.LastModified, result.ContentType, result.ContentEncoding,
		result.ContentDisposition, result.CacheControl, result.Metadata)
	info.ETag = string(value(result.ETag))
	info.Version = value(result.VersionID)
	return &storagecore.ObjectReader{ReadCloser: result.Body, Info: info}, nil
}

// PutObject validates the exact byte count before the SDK commits uploaded blocks.
// Uploads are limited to 3,355,443,200,000 bytes (50,000 blocks of at most 64 MiB).
func (d *driver) PutObject(ctx context.Context, key string, body io.Reader, opts storagecore.PutObjectOptions) (storagecore.ObjectInfo, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return storagecore.ObjectInfo{}, err
	}
	name, err := d.objectKey(key, false)
	if err != nil {
		return storagecore.ObjectInfo{}, err
	}
	if body == nil || opts.Size < 0 {
		return storagecore.ObjectInfo{}, fmt.Errorf("%w: Azure Blob stream requires a reader and nonnegative size", storagecore.ErrForbidden)
	}
	blockSize, err := uploadBlockSize(opts.Size)
	if err != nil {
		return storagecore.ObjectInfo{}, err
	}
	m := opts.Metadata
	values := make(map[string]*string, len(m.Values))
	for k, v := range m.Values {
		name := strings.ToLower(k)
		if _, exists := values[name]; exists {
			return storagecore.ObjectInfo{}, fmt.Errorf("%w: duplicate Azure Blob metadata key %q", storagecore.ErrForbidden, k)
		}
		values[name] = &v
	}
	reader := &exactReader{ctx: ctx, reader: io.LimitedReader{R: body, N: opts.Size}}
	result, err := d.container.NewBlockBlobClient(name).UploadStream(ctx, reader, &blockblob.UploadStreamOptions{
		BlockSize: blockSize, Concurrency: 2, Metadata: values,
		HTTPHeaders: &blob.HTTPHeaders{
			BlobContentType: optional(m.ContentType), BlobContentEncoding: optional(m.ContentEncoding),
			BlobContentDisposition: optional(m.ContentDisposition), BlobCacheControl: optional(m.CacheControl),
		},
	})
	if err != nil {
		return storagecore.ObjectInfo{}, wrapError(err)
	}
	return storagecore.ObjectInfo{
		Key: key, Size: opts.Size, ETag: string(value(result.ETag)), Version: value(result.VersionID),
		ModifiedAt: value(result.LastModified), Metadata: m,
	}, nil
}

// uploadBlockSize keeps uploads within Azure's block count limit and bounds each buffer.
func uploadBlockSize(size int64) (int64, error) {
	const (
		minBlockSize = 4 << 20
		maxBlockSize = 64 << 20
		blockUnit    = 1 << 20
	)
	if size < 0 || size > maxBlockSize*int64(blockblob.MaxBlocks) {
		return 0, fmt.Errorf("%w: Azure Blob upload size must be between 0 and %d bytes", storagecore.ErrForbidden, maxBlockSize*int64(blockblob.MaxBlocks))
	}
	// Validate the upper bound before rounding so even an int64 maximum cannot overflow.
	blockSize := (size + int64(blockblob.MaxBlocks) - 1) / int64(blockblob.MaxBlocks)
	blockSize = (blockSize + blockUnit - 1) / blockUnit * blockUnit
	return max(minBlockSize, blockSize), nil
}

// WalkObjects visits the provider's pages without building a logical directory tree.
func (d *driver) WalkObjects(ctx context.Context, prefix string, visit func(storagecore.ObjectInfo) error) error {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	name, err := d.objectKey(prefix, true)
	if err != nil {
		return err
	}
	pager := d.container.NewListBlobsFlatPager(&container.ListBlobsFlatOptions{
		Prefix: &name, Include: container.ListBlobsInclude{Metadata: true},
	})
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return wrapError(err)
		}
		if page.Segment == nil {
			continue
		}
		for _, item := range page.Segment.BlobItems {
			if err := ctx.Err(); err != nil {
				return err
			}
			if item.Properties == nil {
				return fmt.Errorf("storage: Azure Blob listing omitted object properties")
			}
			key := value(item.Name)
			if d.prefix != "" {
				var ok bool
				key, ok = strings.CutPrefix(key, d.prefix+"/")
				if !ok || key == "" {
					return fmt.Errorf("%w: Azure Blob listing returned a key outside the disk", storagecore.ErrUnsupported)
				}
			}
			p := item.Properties
			info := objectInfo(key, p.ContentLength, p.LastModified, p.ContentType, p.ContentEncoding,
				p.ContentDisposition, p.CacheControl, item.Metadata)
			info.ETag = string(value(p.ETag))
			info.Version = value(item.VersionID)
			if err := visit(info); err != nil {
				return err
			}
		}
	}
	return nil
}

type exactReader struct {
	ctx    context.Context
	reader io.LimitedReader
}

// Read distinguishes a short stream and probes for surplus data before reporting EOF.
func (r *exactReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	if len(p) == 0 {
		return 0, nil
	}
	if r.reader.N == 0 {
		var extra [1]byte
		n, err := io.ReadFull(r.reader.R, extra[:])
		if n != 0 {
			return 0, fmt.Errorf("%w: Azure Blob stream exceeds its declared size", storagecore.ErrForbidden)
		}
		return 0, err
	}
	n, err := r.reader.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		// The SDK can discard an error returned alongside a full block.
		return 0, err
	}
	if errors.Is(err, io.EOF) && r.reader.N != 0 {
		return n, io.ErrUnexpectedEOF
	}
	if errors.Is(err, io.EOF) && n > 0 {
		return n, nil
	}
	return n, err
}

// objectInfo translates the portable fields shared by downloads and listings.
func objectInfo(key string, size *int64, modified *time.Time, contentType, encoding, disposition, cache *string, metadata map[string]*string) storagecore.ObjectInfo {
	var values map[string]string
	if len(metadata) > 0 {
		values = make(map[string]string, len(metadata))
		for k, v := range metadata {
			values[strings.ToLower(k)] = value(v)
		}
	}
	return storagecore.ObjectInfo{
		Key: key, Size: value(size), ModifiedAt: value(modified),
		Metadata: storagecore.ObjectMetadata{
			ContentType: value(contentType), ContentEncoding: value(encoding),
			ContentDisposition: value(disposition), CacheControl: value(cache), Values: values,
		},
	}
}

// optional leaves unset HTTP properties to the service defaults.
func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
