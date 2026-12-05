package s3storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	"github.com/aws/smithy-go/middleware"
	"github.com/aws/smithy-go/transport/http"

	"github.com/goforj/storage/storagecore"
)

// init registers the S3 driver with storagecore's runtime registry.
func init() {
	storagecore.RegisterDriver("s3", func(ctx context.Context, cfg storagecore.ResolvedConfig) (storagecore.Storage, error) {
		return newFromDiskConfig(ctx, cfg)
	})
}

type driver struct {
	httpEndpoint    bool
	unsignedPayload bool
	client          s3API
	presign         s3PresignAPI
	bucket          string
	prefix          string
	endpoint        string
}

type s3API interface {
	CopyObject(context.Context, *s3.CopyObjectInput, ...func(*s3.Options)) (*s3.CopyObjectOutput, error)
	GetObject(context.Context, *s3.GetObjectInput, ...func(*s3.Options)) (*s3.GetObjectOutput, error)
	PutObject(context.Context, *s3.PutObjectInput, ...func(*s3.Options)) (*s3.PutObjectOutput, error)
	DeleteObject(context.Context, *s3.DeleteObjectInput, ...func(*s3.Options)) (*s3.DeleteObjectOutput, error)
	HeadObject(context.Context, *s3.HeadObjectInput, ...func(*s3.Options)) (*s3.HeadObjectOutput, error)
	ListObjectsV2(context.Context, *s3.ListObjectsV2Input, ...func(*s3.Options)) (*s3.ListObjectsV2Output, error)
}

type s3PresignAPI interface {
	PresignPutObject(context.Context, *s3.PutObjectInput, ...func(*s3.PresignOptions)) (*v4.PresignedHTTPRequest, error)
	PresignGetObject(context.Context, *s3.GetObjectInput, ...func(*s3.PresignOptions)) (*v4.PresignedHTTPRequest, error)
}

var buildS3Clients = func(cfg aws.Config, resolved storagecore.ResolvedConfig) (s3API, s3PresignAPI) {
	client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.UsePathStyle = resolved.S3UsePathStyle
		if resolved.S3UnsignedPayload {
			o.APIOptions = append(o.APIOptions, useUnsignedPayload)
		}
	})
	return client, s3.NewPresignClient(client)
}

// useUnsignedPayload swaps hashing for the S3-compatible unsigned payload sentinel when supported by the operation.
func useUnsignedPayload(stack *middleware.Stack) error {
	compute := &v4.ComputePayloadSHA256{}
	if _, ok := stack.Finalize.Get(compute.ID()); !ok {
		return nil
	}
	return v4.SwapComputePayloadSHA256ForUnsignedPayloadMiddleware(stack)
}

// Config defines an S3-backed storage disk.
// @group GoDoc
type Config struct {
	Bucket          string
	Endpoint        string
	Region          string
	AccessKeyID     string
	SecretAccessKey string
	UsePathStyle    bool
	UnsignedPayload bool
	Prefix          string
}

// DriverName returns the registry name for S3 storage.
func (Config) DriverName() string { return "s3" }

// ResolvedConfig translates Config into the shared driver boundary.
func (c Config) ResolvedConfig() storagecore.ResolvedConfig {
	return storagecore.ResolvedConfig{
		Driver:            "s3",
		S3Bucket:          c.Bucket,
		S3Endpoint:        c.Endpoint,
		S3Region:          c.Region,
		S3AccessKeyID:     c.AccessKeyID,
		S3SecretAccessKey: c.SecretAccessKey,
		S3UsePathStyle:    c.UsePathStyle,
		S3UnsignedPayload: c.UnsignedPayload,
		Prefix:            c.Prefix,
	}
}

// Close returns nil because the AWS SDK manages the client transport.
func (d *driver) Close() error { return nil }

// New prepares an S3 disk for an existing bucket. This example uses the default AWS credential chain.
// @group Driver Constructors
//
// Example: s3 storage
//
//	disk, err := s3storage.New(context.Background(), s3storage.Config{
//		Bucket: "uploads",
//		Region: "us-east-1",
//	})
//	if err != nil {
//		log.Fatal(err)
//	}
//	defer disk.Close()
func New(ctx context.Context, cfg Config) (storagecore.Storage, error) {
	return newFromDiskConfig(ctx, cfg.ResolvedConfig())
}

// newFromDiskConfig validates the namespace and connection settings before constructing AWS clients.
func newFromDiskConfig(ctx context.Context, cfg storagecore.ResolvedConfig) (storagecore.Storage, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cfg.S3Bucket == "" {
		return nil, fmt.Errorf("storage: s3 storage requires S3Bucket")
	}
	if cfg.S3Region == "" {
		return nil, fmt.Errorf("storage: s3 storage requires S3Region")
	}
	if (cfg.S3AccessKeyID == "") != (cfg.S3SecretAccessKey == "") {
		return nil, fmt.Errorf("storage: s3 access key ID and secret access key must be provided together")
	}
	if cfg.S3Endpoint != "" {
		endpoint, err := normalizeEndpoint(cfg.S3Endpoint)
		if err != nil {
			return nil, err
		}
		cfg.S3Endpoint = endpoint
	}

	prefix, err := storagecore.NormalizePath(cfg.Prefix)
	if err != nil {
		return nil, err
	}

	awsCfg, err := loadAWSConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("storage: load aws config: %w", err)
	}
	client, presign := buildS3Clients(awsCfg, cfg)
	endpoint := cfg.S3Endpoint
	// SDK options include endpoint overrides inherited from environment and shared AWS configuration.
	if endpoint == "" {
		if configured, ok := client.(interface{ Options() s3.Options }); ok {
			endpoint = aws.ToString(configured.Options().BaseEndpoint)
		}
	}

	return &driver{
		httpEndpoint:    strings.HasPrefix(strings.ToLower(endpoint), "http://"),
		unsignedPayload: cfg.S3UnsignedPayload,
		client:          client,
		presign:         presign,
		bucket:          cfg.S3Bucket,
		prefix:          prefix,
		endpoint:        endpoint,
	}, nil
}

// loadAWSConfig builds an AWS configuration without changing process-global SDK state.
func loadAWSConfig(ctx context.Context, cfg storagecore.ResolvedConfig) (aws.Config, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return aws.Config{}, err
	}
	optFns := []func(*config.LoadOptions) error{
		config.WithRegion(cfg.S3Region),
	}
	if cfg.S3Endpoint != "" {
		endpoint, err := normalizeEndpoint(cfg.S3Endpoint)
		if err != nil {
			return aws.Config{}, err
		}
		optFns = append(optFns, config.WithEndpointResolverWithOptions(
			aws.EndpointResolverWithOptionsFunc(func(service, region string, options ...interface{}) (aws.Endpoint, error) {
				return aws.Endpoint{
					URL:               endpoint,
					HostnameImmutable: true,
				}, nil
			}),
		))
	}
	if cfg.S3AccessKeyID != "" || cfg.S3SecretAccessKey != "" {
		optFns = append(optFns, config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(cfg.S3AccessKeyID, cfg.S3SecretAccessKey, "")))
	}
	return config.LoadDefaultConfig(ctx, optFns...)
}

// Get reads an object while observing cancellation and always closes the response body.
func (d *driver) Get(ctx context.Context, p string) ([]byte, error) {
	ctx = normalizeContext(ctx)
	body, err := d.ReadStream(ctx, p)
	if err != nil {
		return nil, err
	}
	var data bytes.Buffer
	_, err = copyContext(ctx, &data, body)
	closeErr := body.Close()
	if err != nil {
		return nil, joinCleanup(wrapError(err), wrapError(closeErr))
	}
	if closeErr != nil {
		return nil, wrapError(closeErr)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return data.Bytes(), nil
}

// ReadStream opens an object using the same logical path as Get.
func (d *driver) ReadStream(ctx context.Context, p string) (io.ReadCloser, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key, err := d.fileKey(p)
	if err != nil {
		return nil, err
	}
	out, err := d.client.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(d.bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return nil, wrapError(err)
	}
	return out.Body, nil
}

// Put replaces an object at a non-root logical path.
func (d *driver) Put(ctx context.Context, p string, contents []byte) error {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	key, err := d.fileKey(p)
	if err != nil {
		return err
	}
	_, err = d.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:        aws.String(d.bucket),
		Key:           aws.String(key),
		Body:          bytes.NewReader(contents),
		ContentLength: aws.Int64(int64(len(contents))),
	})
	if err != nil {
		return wrapError(err)
	}
	return nil
}

// MakeDir creates an empty S3 directory marker and treats the logical root as already present.
func (d *driver) MakeDir(ctx context.Context, p string) error {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	normalized, err := storagecore.NormalizePath(p)
	if err != nil {
		return err
	}
	if normalized == "" {
		return nil
	}
	key, err := d.key(normalized)
	if err != nil {
		return err
	}
	markerKey := aws.String(key + "/")
	_, err = d.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket:        aws.String(d.bucket),
		Key:           markerKey,
		Body:          bytes.NewReader(nil),
		ContentLength: aws.Int64(0),
		IfNoneMatch:   aws.String("*"),
	})
	err = wrapError(err)
	if !errors.Is(err, storagecore.ErrConflict) {
		return err
	}
	// A repeated mkdir is successful only when an empty marker is present.
	marker, headErr := d.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(d.bucket), Key: markerKey})
	if isNotFound(headErr) {
		return err
	}
	if headErr != nil {
		return wrapError(headErr)
	}
	if marker.ContentLength == nil || *marker.ContentLength != 0 {
		return fmt.Errorf("%w: S3 key %q already exists and is not a verified empty marker", storagecore.ErrConflict, *markerKey)
	}
	return nil
}

// Delete removes a file or an empty directory marker without recursively deleting children.
func (d *driver) Delete(ctx context.Context, p string) error {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	normalized, err := storagecore.NormalizePath(p)
	if err != nil {
		return err
	}
	if normalized == "" {
		return fmt.Errorf("%w: deleting the S3 root is not allowed", storagecore.ErrForbidden)
	}
	key, err := d.key(normalized)
	if err != nil {
		return err
	}
	entry, err := d.Stat(ctx, p)
	if err != nil {
		return err
	}
	if entry.IsDir {
		return d.DeleteMoveDirectory(ctx, p)
	}
	return d.deleteFileKey(ctx, key)
}

// DeleteMoveDirectory removes an empty directory marker only if its observed ETag still matches.
func (d *driver) DeleteMoveDirectory(ctx context.Context, p string) error {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	key, err := d.key(p)
	if err != nil {
		return err
	}
	if d.stripPrefix(key) == "" {
		return fmt.Errorf("%w: logical root cannot be deleted", storagecore.ErrForbidden)
	}
	out, err := d.client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
		Bucket:  aws.String(d.bucket),
		Prefix:  aws.String(key + "/"),
		MaxKeys: aws.Int32(2),
	})
	if err != nil {
		return wrapError(err)
	}
	if len(out.CommonPrefixes) > 0 || aws.ToBool(out.IsTruncated) || len(out.Contents) > 1 {
		return fmt.Errorf("%w: directory not empty", storagecore.ErrForbidden)
	}
	if len(out.Contents) == 0 {
		return nil
	}
	marker := out.Contents[0]
	markerKey := key + "/"
	if aws.ToString(marker.Key) != markerKey {
		return fmt.Errorf("%w: directory not empty", storagecore.ErrForbidden)
	}
	revision, err := emptyMarkerRevision(marker)
	if err != nil {
		return err
	}
	_, err = d.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(d.bucket), Key: aws.String(markerKey), IfMatch: aws.String(revision),
	})
	return wrapError(err)
}

// emptyMarkerRevision verifies a trailing-slash object is an empty marker that can be deleted conditionally.
func emptyMarkerRevision(marker types.Object) (string, error) {
	key := aws.ToString(marker.Key)
	if aws.ToInt64(marker.Size) != 0 {
		return "", fmt.Errorf("%w: S3 directory key %q contains object data", storagecore.ErrUnsupported, key)
	}
	revision := strings.TrimSpace(aws.ToString(marker.ETag))
	if marker.Size == nil || revision == "" || revision == "*" {
		return "", fmt.Errorf("%w: S3 did not return the size and a specific ETag for marker %q", storagecore.ErrUnsupported, key)
	}
	return revision, nil
}

// Stat resolves files, explicit directory markers, and implicit S3 directories.
func (d *driver) Stat(ctx context.Context, p string) (storagecore.Entry, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return storagecore.Entry{}, err
	}
	normalized, err := storagecore.NormalizePath(p)
	if err != nil {
		return storagecore.Entry{}, err
	}
	if normalized == "" {
		return storagecore.Entry{Path: "", IsDir: true}, nil
	}
	key, err := d.key(normalized)
	if err != nil {
		return storagecore.Entry{}, err
	}
	out, err := d.client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(d.bucket),
		Key:    aws.String(key),
	})
	if err == nil {
		return storagecore.Entry{Path: d.stripPrefix(key), Size: aws.ToInt64(out.ContentLength), IsDir: false}, nil
	}
	if !isNotFound(err) {
		return storagecore.Entry{}, wrapError(err)
	}
	if _, dirErr := d.client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(d.bucket),
		Key:    aws.String(key + "/"),
	}); dirErr == nil {
		return storagecore.Entry{Path: d.stripPrefix(key), IsDir: true}, nil
	} else if !isNotFound(dirErr) {
		return storagecore.Entry{}, wrapError(dirErr)
	}
	prefix := key
	if prefix != "" {
		prefix += "/"
	}
	listOut, listErr := d.client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
		Bucket:  aws.String(d.bucket),
		Prefix:  aws.String(prefix),
		MaxKeys: aws.Int32(1),
	})
	if listErr != nil {
		return storagecore.Entry{}, wrapError(listErr)
	}
	if len(listOut.Contents) > 0 || len(listOut.CommonPrefixes) > 0 {
		return storagecore.Entry{Path: d.stripPrefix(key), IsDir: true}, nil
	}
	return storagecore.Entry{}, wrapError(err)
}

// Exists reports only file objects because directory presence is exposed through Stat.
func (d *driver) Exists(ctx context.Context, p string) (bool, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return false, err
	}
	normalized, err := storagecore.NormalizePath(p)
	if err != nil {
		return false, err
	}
	if normalized == "" {
		return false, nil
	}
	key, err := d.key(normalized)
	if err != nil {
		return false, err
	}
	_, err = d.client.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(d.bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		if isNotFound(err) {
			return false, nil
		}
		return false, wrapError(err)
	}
	return true, nil
}

// List returns immediate children in deterministic path order across all S3 pages.
func (d *driver) List(ctx context.Context, p string) ([]storagecore.Entry, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	prefix, err := d.key(p)
	if err != nil {
		return nil, err
	}
	if prefix != "" && !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}

	entryByPath := make(map[string]storagecore.Entry)
	seenTokens := make(map[string]struct{})
	var token *string
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		out, err := d.client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
			Bucket:            aws.String(d.bucket),
			Prefix:            aws.String(prefix),
			Delimiter:         aws.String("/"),
			ContinuationToken: token,
		})
		if err != nil {
			return nil, wrapError(err)
		}
		for _, cp := range out.CommonPrefixes {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			rel := strings.TrimSuffix(d.stripPrefix(aws.ToString(cp.Prefix)), "/")
			if rel == "" {
				continue
			}
			if err := storagecore.ValidateEntryPath(rel); err != nil {
				return nil, err
			}
			addDirectoryEntry(entryByPath, rel)
		}
		for _, obj := range out.Contents {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if strings.HasSuffix(aws.ToString(obj.Key), "/") {
				continue
			}
			rel := d.stripPrefix(aws.ToString(obj.Key))
			if rel == "" {
				continue
			}
			if err := storagecore.ValidateEntryPath(rel); err != nil {
				return nil, err
			}
			entryByPath[rel] = storagecore.Entry{
				Path:  rel,
				Size:  aws.ToInt64(obj.Size),
				IsDir: false,
			}
		}
		if !aws.ToBool(out.IsTruncated) {
			break
		}
		token, err = nextListingToken(out, seenTokens)
		if err != nil {
			return nil, err
		}
	}
	entries := make([]storagecore.Entry, 0, len(entryByPath))
	for _, entry := range entryByPath {
		entries = append(entries, entry)
	}
	slices.SortFunc(entries, func(a, b storagecore.Entry) int {
		return strings.Compare(a.Path, b.Path)
	})
	return entries, nil
}

// nextListingToken rejects a truncated listing that cannot advance to a fresh page.
func nextListingToken(page *s3.ListObjectsV2Output, seen map[string]struct{}) (*string, error) {
	next := aws.ToString(page.NextContinuationToken)
	if _, repeated := seen[next]; next == "" || repeated {
		return nil, fmt.Errorf("%w: S3 directory listing did not advance", storagecore.ErrUnsupported)
	}
	seen[next] = struct{}{}
	return page.NextContinuationToken, nil
}

// ListPage paginates the driver's deterministic logical listing.
func (d *driver) ListPage(ctx context.Context, p string, offset, limit int) (storagecore.ListPageResult, error) {
	entries, err := d.List(ctx, p)
	if err != nil {
		return storagecore.ListPageResult{}, err
	}
	return storagecore.PaginateEntries(entries, offset, limit), nil
}

// Walk traverses files and synthesized directories in deterministic path order.
func (d *driver) Walk(ctx context.Context, p string, fn func(storagecore.Entry) error) error {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	if fn == nil {
		return fmt.Errorf("%w: walk callback is required", storagecore.ErrForbidden)
	}
	normalized, err := storagecore.NormalizePath(p)
	if err != nil {
		return err
	}
	prefix, err := d.key(normalized)
	if err != nil {
		return err
	}
	requestedPath := normalized
	if normalized != "" {
		if head, err := d.client.HeadObject(ctx, &s3.HeadObjectInput{
			Bucket: aws.String(d.bucket),
			Key:    aws.String(prefix),
		}); err == nil {
			return fn(storagecore.Entry{Path: requestedPath, Size: aws.ToInt64(head.ContentLength)})
		} else if !isNotFound(err) {
			return wrapError(err)
		}
	}
	if prefix != "" {
		prefix += "/"
	}

	return d.walkDirectory(ctx, requestedPath, prefix, false, fn)
}

// walkDirectory lists descendants and preserves both entry kinds for typed directory moves.
func (d *driver) walkDirectory(ctx context.Context, requestedPath, prefix string, separateKinds bool, fn func(storagecore.Entry) error) error {
	entryByPath := map[string]storagecore.Entry{}
	directoryEntries := entryByPath
	if separateKinds {
		directoryEntries = map[string]storagecore.Entry{}
	}
	seenTokens := make(map[string]struct{})
	found := requestedPath == ""
	var token *string
	for {
		out, err := d.client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
			Bucket:            aws.String(d.bucket),
			Prefix:            aws.String(prefix),
			ContinuationToken: token,
		})
		if err != nil {
			return wrapError(err)
		}
		for _, obj := range out.Contents {
			if err := ctx.Err(); err != nil {
				return err
			}
			key := aws.ToString(obj.Key)
			if separateKinds && !strings.HasPrefix(key, prefix) {
				return fmt.Errorf("%w: S3 listing returned an object outside %q", storagecore.ErrUnsupported, requestedPath)
			}
			if key != "" {
				found = true
			}
			if err := storagecore.ValidateEntryPath(strings.TrimSuffix(d.stripPrefix(key), "/")); err != nil {
				return err
			}
			if strings.HasSuffix(key, "/") {
				if separateKinds {
					if _, err := emptyMarkerRevision(obj); err != nil {
						return err
					}
				}
				dir := strings.TrimSuffix(d.stripPrefix(key), "/")
				if dir != "" && dir != requestedPath && (requestedPath == "" || strings.HasPrefix(dir, requestedPath+"/")) {
					addDirectoryEntry(directoryEntries, dir)
					for _, parent := range recursiveParentDirs(dir + "/marker") {
						if parent != requestedPath && (requestedPath == "" || strings.HasPrefix(parent, requestedPath+"/")) {
							addDirectoryEntry(directoryEntries, parent)
						}
					}
				}
				continue
			}
			rel := d.stripPrefix(key)
			if rel == "" {
				continue
			}
			for _, dir := range recursiveParentDirs(rel) {
				if dir == requestedPath || (requestedPath != "" && !strings.HasPrefix(dir, requestedPath+"/")) {
					continue
				}
				addDirectoryEntry(directoryEntries, dir)
			}
			entryByPath[rel] = storagecore.Entry{
				Path:  rel,
				Size:  aws.ToInt64(obj.Size),
				IsDir: false,
			}
		}
		if !aws.ToBool(out.IsTruncated) {
			break
		}
		token, err = nextListingToken(out, seenTokens)
		if err != nil {
			return err
		}
	}
	if !found {
		return fmt.Errorf("%w: object not found", storagecore.ErrNotFound)
	}
	entries := make([]storagecore.Entry, 0, len(entryByPath))
	for _, entry := range entryByPath {
		entries = append(entries, entry)
	}
	if separateKinds {
		for _, entry := range directoryEntries {
			entries = append(entries, entry)
		}
	}
	slices.SortFunc(entries, func(a, b storagecore.Entry) int {
		return strings.Compare(a.Path, b.Path)
	})
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := fn(entry); err != nil {
			return err
		}
	}
	return nil
}

// Copy duplicates an object on the provider, preserving its metadata.
func (d *driver) Copy(ctx context.Context, src, dst string) error {
	_, err := d.copyFile(ctx, src, dst)
	return err
}

// CopyMoveFile copies an observed object and returns its revision for move cleanup.
func (d *driver) CopyMoveFile(ctx context.Context, src, dst string) (string, error) {
	source, err := d.copyFile(ctx, src, dst)
	if err != nil {
		return "", err
	}
	return moveRevision(source), nil
}

// copyFile chooses the provider's single or multipart copy based on the observed size.
func (d *driver) copyFile(ctx context.Context, src, dst string) (*s3.HeadObjectOutput, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	srcKey, err := d.key(src)
	if err != nil {
		return nil, err
	}
	dstKey, err := d.key(dst)
	if err != nil {
		return nil, err
	}
	if d.stripPrefix(srcKey) == "" || d.stripPrefix(dstKey) == "" {
		return nil, fmt.Errorf("%w: copy requires non-root paths", storagecore.ErrForbidden)
	}
	source, err := d.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(d.bucket), Key: aws.String(srcKey)})
	if err != nil {
		return nil, wrapError(err)
	}
	if srcKey == dstKey {
		return source, nil
	}
	if aws.ToString(source.ETag) == "" {
		return nil, fmt.Errorf("%w: S3 provider did not supply a source ETag", storagecore.ErrUnsupported)
	}
	if aws.ToInt64(source.ContentLength) > maxSingleCopySize {
		return source, d.copyMultipart(ctx, srcKey, dstKey, source)
	}
	return source, d.copyObject(ctx, copySource(d.bucket, srcKey), dstKey, source.ETag)
}

// copyObject replaces the destination only when the provider accepts the source precondition.
func (d *driver) copyObject(ctx context.Context, from, dst string, etag *string, options ...func(*s3.Options)) error {
	_, err := d.client.CopyObject(ctx, &s3.CopyObjectInput{
		Bucket:            aws.String(d.bucket),
		Key:               aws.String(dst),
		CopySource:        aws.String(from),
		CopySourceIfMatch: etag,
		MetadataDirective: types.MetadataDirectiveCopy,
	}, options...)
	return wrapError(err)
}

// copySource escapes keys and preserves the distinct object ARN form used by access points.
func copySource(bucket, key string) string {
	if strings.HasPrefix(bucket, "arn:") {
		return strings.ReplaceAll(url.QueryEscape(bucket+"/object/"+key), "+", "%20")
	}
	return bucket + "/" + strings.ReplaceAll(url.QueryEscape(key), "+", "%20")
}

// DeleteMoveFile rechecks the copied revision before requesting an ETag-conditional delete.
func (d *driver) DeleteMoveFile(ctx context.Context, src, revision string) error {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	key, err := d.key(src)
	if err != nil {
		return err
	}
	if d.stripPrefix(key) == "" || revision == "" {
		return fmt.Errorf("%w: conditional deletion requires an object path and revision token", storagecore.ErrForbidden)
	}
	source, err := d.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(d.bucket), Key: aws.String(key)})
	if err != nil {
		return wrapError(err)
	}
	if aws.ToString(source.ETag) == "" || moveRevision(source) != revision {
		return fmt.Errorf("%w: S3 source changed after copy", storagecore.ErrConflict)
	}
	_, err = d.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(d.bucket), Key: aws.String(key), IfMatch: source.ETag,
	})
	return wrapError(err)
}

// Move moves files or directory trees without deleting identical source paths.
func (d *driver) Move(ctx context.Context, src, dst string) error {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	normalizedSrc, err := storagecore.NormalizePath(src)
	if err != nil {
		return err
	}
	normalizedDst, err := storagecore.NormalizePath(dst)
	if err != nil {
		return err
	}
	if normalizedSrc == "" || normalizedDst == "" {
		return fmt.Errorf("%w: move requires non-root paths", storagecore.ErrForbidden)
	}
	srcEntry, err := d.Stat(ctx, src)
	if err != nil {
		return err
	}
	if normalizedSrc == normalizedDst {
		return nil
	}
	if srcEntry.IsDir {
		return d.MoveEntry(ctx, srcEntry, normalizedDst)
	}
	revision, err := d.CopyMoveFile(ctx, src, dst)
	if err != nil {
		return err
	}
	return d.DeleteMoveFile(ctx, src, revision)
}

// URL returns a presigned file URL with a bounded lifetime.
func (d *driver) URL(ctx context.Context, p string) (string, error) {
	request, err := d.SignDownload(ctx, p, 15*time.Minute)
	return request.URL, err
}

// key resolves a caller path beneath the configured S3 prefix.
func (d *driver) key(p string) (string, error) {
	normalized, err := storagecore.NormalizePath(p)
	if err != nil {
		return "", err
	}
	return storagecore.JoinPrefix(d.prefix, normalized), nil
}

// stripPrefix converts an S3 key back to a logical storage path.
func (d *driver) stripPrefix(k string) string {
	if d.prefix == "" {
		return k
	}
	if k == d.prefix {
		return ""
	}
	return strings.TrimPrefix(k, d.prefix+"/")
}

// recursiveParentDirs derives every directory implied by an object path.
func recursiveParentDirs(p string) []string {
	dir := path.Dir(p)
	if dir == "." || dir == "" {
		return nil
	}
	parts := strings.Split(dir, "/")
	out := make([]string, 0, len(parts))
	for i := range parts {
		out = append(out, strings.Join(parts[:i+1], "/"))
	}
	return out
}

// addDirectoryEntry preserves an explicit file when S3 contains colliding file and directory keys.
func addDirectoryEntry(entries map[string]storagecore.Entry, path string) {
	if existing, ok := entries[path]; ok && !existing.IsDir {
		return
	}
	entries[path] = storagecore.Entry{Path: path, IsDir: true}
}

// wrapError maps modeled and HTTP-level AWS errors to storagecore sentinels.
func wrapError(err error) error {
	if err == nil {
		return nil
	}
	var nfe *types.NotFound
	if errors.As(err, &nfe) {
		return fmt.Errorf("%w: %w", storagecore.ErrNotFound, err)
	}
	var noSuchKey *types.NoSuchKey
	if errors.As(err, &noSuchKey) {
		return fmt.Errorf("%w: %w", storagecore.ErrNotFound, err)
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		switch strings.ToLower(apiErr.ErrorCode()) {
		case "nosuchbucket", "nosuchkey", "notfound":
			return fmt.Errorf("%w: %w", storagecore.ErrNotFound, err)
		case "preconditionfailed", "conditionalrequestconflict":
			return fmt.Errorf("%w: %w", storagecore.ErrConflict, err)
		case "accessdenied", "forbidden", "unauthorized", "invalidaccesskeyid", "signaturedoesnotmatch":
			return fmt.Errorf("%w: %w", storagecore.ErrForbidden, err)
		}
	}
	var responseErr *http.ResponseError
	if errors.As(err, &responseErr) {
		switch responseErr.HTTPStatusCode() {
		case 404:
			return fmt.Errorf("%w: %w", storagecore.ErrNotFound, err)
		case 409, 412:
			return fmt.Errorf("%w: %w", storagecore.ErrConflict, err)
		case 401, 403:
			return fmt.Errorf("%w: %w", storagecore.ErrForbidden, err)
		}
	}
	return err
}

// normalizeEndpoint accepts only absolute HTTP endpoints safe for the AWS resolver.
func normalizeEndpoint(endpoint string) (string, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return "", fmt.Errorf("storage: s3 endpoint must be an absolute http or https URL")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("storage: s3 endpoint must not contain user info, a query, or a fragment")
	}
	return strings.TrimRight(parsed.String(), "/"), nil
}

// copyContext stops stream processing promptly when the caller cancels.
func copyContext(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	buffer := make([]byte, 32*1024)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		read, readErr := src.Read(buffer)
		if read > 0 {
			written, writeErr := dst.Write(buffer[:read])
			total += int64(written)
			if writeErr != nil {
				return total, writeErr
			}
			if written != read {
				return total, io.ErrShortWrite
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return total, nil
			}
			return total, readErr
		}
	}
}

// joinCleanup preserves a primary failure while retaining response cleanup errors.
func joinCleanup(primary, cleanup error) error {
	if cleanup == nil {
		return primary
	}
	if primary == nil {
		return cleanup
	}
	return errors.Join(primary, cleanup)
}

// isNotFound recognizes every not-found shape handled by wrapError.
func isNotFound(err error) bool {
	return errors.Is(wrapError(err), storagecore.ErrNotFound)
}
