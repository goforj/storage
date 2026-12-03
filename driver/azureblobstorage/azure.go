// Package azureblobstorage connects Storage to Azure Blob Storage containers.
package azureblobstorage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blockblob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/sas"
	"github.com/goforj/storage/storagecore"
)

var (
	_ storagecore.Storage             = (*driver)(nil)
	_ storagecore.ContextStorage      = (*driver)(nil)
	_ storagecore.ContextPagedStorage = (*driver)(nil)
	_ storagecore.ObjectStorage       = (*driver)(nil)
)

// Config selects a container and either an Entra-authenticated account URL or
// a connection string. The container must already exist.
//
// Set AccountURL to use Azure Identity. Use ConnectionString for account-key authentication or Azurite. Signed read URLs require a connection string with an account key. Streaming uploads support blobs up to 3.05 TiB.
// @group Driver Config
//
// Example: configure the disk
//
//	cfg := azureblobstorage.Config{
//		AccountURL: "https://example.blob.core.windows.net",
//		Container:  "backups",
//		Prefix:     "nightly",
//	}
//	_ = cfg
type Config struct {
	AccountURL       string
	Container        string
	ConnectionString string
	Prefix           string
}

// DriverName identifies Azure Blob Storage in the registry.
// @group Driver Config
//
// Example: identify the driver
//
//	fmt.Println((azureblobstorage.Config{}).DriverName())
//	// Output: azureblob
func (Config) DriverName() string { return "azureblob" }

// ResolvedConfig carries Azure Blob settings to registry-based construction.
// @group Driver Config
//
// Example: inspect the disk prefix
//
//	cfg := azureblobstorage.Config{Prefix: "backups"}
//	fmt.Println(cfg.ResolvedConfig().Prefix)
//	// Output: backups
func (c Config) ResolvedConfig() storagecore.ResolvedConfig {
	return storagecore.ResolvedConfig{
		Driver: c.DriverName(), Prefix: c.Prefix,
		AzureBlobAccountURL: c.AccountURL, AzureBlobContainer: c.Container,
		AzureBlobConnectionString: c.ConnectionString,
	}
}

const directoryMarker = "goforj_directory"

type driver struct {
	container *container.Client
	prefix    string
	signURLs  bool
}

// init registers the driver for typed construction.
func init() { storagecore.RegisterDriver((Config{}).DriverName(), open) }

// New prepares a client without contacting Azure or creating a container.
// @group Driver Constructors
//
// Example: open a disk
//
//	disk, err := azureblobstorage.New(azureblobstorage.Config{
//		Container:       "backups",
//		ConnectionString: os.Getenv("AZURE_STORAGE_CONNECTION_STRING"),
//	})
//	if err != nil {
//		log.Fatal(err)
//	}
//	_ = disk
func New(cfg Config) (storagecore.Storage, error) {
	return open(context.Background(), cfg.ResolvedConfig())
}

// open selects one credential mode and normalizes the optional disk prefix.
func open(ctx context.Context, cfg storagecore.ResolvedConfig) (storagecore.Storage, error) {
	if err := normalizeContext(ctx).Err(); err != nil {
		return nil, err
	}
	if !validContainer(cfg.AzureBlobContainer) {
		return nil, fmt.Errorf("%w: invalid Azure Blob container", storagecore.ErrForbidden)
	}
	prefix, err := storagecore.NormalizePath(cfg.Prefix)
	if err != nil {
		return nil, err
	}
	accountURL, connString := cfg.AzureBlobAccountURL, cfg.AzureBlobConnectionString
	if (accountURL == "") == (connString == "") {
		return nil, fmt.Errorf("%w: set either Azure Blob AccountURL or ConnectionString", storagecore.ErrForbidden)
	}
	var client *azblob.Client
	if connString != "" {
		client, err = azblob.NewClientFromConnectionString(connString, nil)
		if err != nil {
			return nil, fmt.Errorf("%w: invalid Azure Blob connection string", storagecore.ErrForbidden)
		}
	} else {
		endpoint, err := url.Parse(accountURL)
		if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" ||
			endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" {
			return nil, fmt.Errorf("%w: Azure Blob AccountURL requires an HTTPS account endpoint", storagecore.ErrForbidden)
		}
		credential, err := azidentity.NewDefaultAzureCredential(nil)
		if err != nil {
			return nil, fmt.Errorf("storage: initialize Azure identity: %w", err)
		}
		client, err = azblob.NewClient(accountURL, credential, nil)
		if err != nil {
			return nil, fmt.Errorf("storage: initialize Azure Blob client: %w", err)
		}
	}
	return &driver{
		container: client.ServiceClient().NewContainerClient(cfg.AzureBlobContainer),
		prefix:    prefix, signURLs: connString != "",
	}, nil
}

// validContainer prevents URL path aliases and permits Azure's reserved containers.
func validContainer(name string) bool {
	switch name {
	case "$root", "$web", "$logs":
		return true
	}
	if len(name) < 3 || len(name) > 63 || strings.HasPrefix(name, "-") ||
		strings.HasSuffix(name, "-") || strings.Contains(name, "--") {
		return false
	}
	return strings.IndexFunc(name, func(r rune) bool {
		return r != '-' && (r < 'a' || r > 'z') && (r < '0' || r > '9')
	}) == -1
}

// logical maps normalized Storage paths to blob names within the configured prefix.
func (d *driver) logical(ctx context.Context, p string, allowRoot bool) (string, string, error) {
	if err := normalizeContext(ctx).Err(); err != nil {
		return "", "", err
	}
	name, err := storagecore.NormalizePath(p)
	if err != nil {
		return "", "", err
	}
	if name == "" && !allowRoot {
		return "", "", fmt.Errorf("%w: Azure Blob operation requires a non-root path", storagecore.ErrForbidden)
	}
	return name, storagecore.JoinPrefix(d.prefix, name), nil
}

// GetContext downloads a complete blob into caller-owned memory.
func (d *driver) GetContext(ctx context.Context, p string) ([]byte, error) {
	name, _, err := d.logical(ctx, p, false)
	if err != nil {
		return nil, err
	}
	reader, err := d.OpenObjectContext(ctx, name, storagecore.OpenObjectOptions{})
	if err != nil {
		return nil, err
	}
	body, err := io.ReadAll(reader)
	return body, wrapError(errors.Join(err, reader.Close()))
}

// PutContext uploads caller-provided bytes through the Azure SDK.
func (d *driver) PutContext(ctx context.Context, p string, contents []byte) error {
	_, key, err := d.logical(ctx, p, false)
	if err != nil {
		return err
	}
	_, err = d.container.NewBlockBlobClient(key).UploadBuffer(normalizeContext(ctx), contents, nil)
	return wrapError(err)
}

// MakeDirContext represents a directory with a zero-byte marker.
func (d *driver) MakeDirContext(ctx context.Context, p string) error {
	ctx = normalizeContext(ctx)
	name, key, err := d.logical(ctx, p, true)
	if err != nil || name == "" {
		return err
	}
	entry, err := d.StatContext(ctx, name)
	if err == nil {
		if entry.IsDir {
			return nil
		}
		return fmt.Errorf("%w: Azure Blob path is a file", storagecore.ErrForbidden)
	}
	if !errors.Is(err, storagecore.ErrNotFound) {
		return err
	}
	// A concurrent object writer may have claimed the marker key.
	star := azcore.ETag("*")
	_, err = d.container.NewBlockBlobClient(key+"/").UploadBuffer(ctx, nil, &blockblob.UploadBufferOptions{
		Metadata: map[string]*string{directoryMarker: optional("true")},
		AccessConditions: &blob.AccessConditions{
			ModifiedAccessConditions: &blob.ModifiedAccessConditions{IfNoneMatch: &star},
		},
	})
	return wrapError(err)
}

// DeleteContext deletes a file or an empty directory marker.
func (d *driver) DeleteContext(ctx context.Context, p string) error {
	ctx = normalizeContext(ctx)
	name, key, err := d.logical(ctx, p, false)
	if err != nil {
		return err
	}
	entry, err := d.StatContext(ctx, name)
	if err != nil {
		return err
	}
	if entry.IsDir {
		return d.DeleteMoveDirectoryContext(ctx, name)
	}
	_, err = d.container.NewBlobClient(key).Delete(ctx, nil)
	return wrapError(err)
}

// DeleteMoveDirectoryContext guards marker deletion during ordinary cleanup and moves.
func (d *driver) DeleteMoveDirectoryContext(ctx context.Context, p string) error {
	ctx = normalizeContext(ctx)
	name, key, err := d.logical(ctx, p, false)
	if err != nil {
		return err
	}
	children, err := d.list(ctx, name, key)
	if err != nil {
		return err
	}
	if len(children) != 0 {
		return fmt.Errorf("%w: Azure Blob directory is not empty", storagecore.ErrForbidden)
	}
	marker := d.container.NewBlobClient(key + "/")
	properties, err := marker.GetProperties(ctx, nil)
	if err != nil {
		return wrapError(err)
	}
	if !isDirectoryMarker(properties.Metadata) || value(properties.ContentLength) != 0 {
		return fmt.Errorf("%w: Azure Blob directory path is backed by an opaque object", storagecore.ErrForbidden)
	}
	if properties.ETag == nil {
		return storagecore.ErrConflict
	}
	_, err = marker.Delete(ctx, &blob.DeleteOptions{AccessConditions: ifMatch(string(*properties.ETag))})
	return wrapError(err)
}

// isDirectoryMarker recognizes marker metadata regardless of HTTP header casing.
func isDirectoryMarker(metadata map[string]*string) bool {
	for key, value := range metadata {
		if strings.EqualFold(key, directoryMarker) && value != nil && *value == "true" {
			return true
		}
	}
	return false
}

// StatContext reads file properties or discovers a directory from a blob prefix.
func (d *driver) StatContext(ctx context.Context, p string) (storagecore.Entry, error) {
	ctx = normalizeContext(ctx)
	name, key, err := d.logical(ctx, p, true)
	if err != nil {
		return storagecore.Entry{}, err
	}
	if name == "" {
		return storagecore.Entry{IsDir: true}, nil
	}
	if properties, err := d.container.NewBlobClient(key).GetProperties(ctx, nil); err == nil {
		return storagecore.Entry{Path: name, Size: value(properties.ContentLength)}, nil
	} else if !errors.Is(wrapError(err), storagecore.ErrNotFound) {
		return storagecore.Entry{}, wrapError(err)
	}
	prefix := key + "/"
	one := int32(1)
	pager := d.container.NewListBlobsFlatPager(&container.ListBlobsFlatOptions{Prefix: &prefix, MaxResults: &one})
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return storagecore.Entry{}, wrapError(err)
		}
		if page.Segment != nil && len(page.Segment.BlobItems) != 0 {
			return storagecore.Entry{Path: name, IsDir: true}, nil
		}
	}
	return storagecore.Entry{}, storagecore.ErrNotFound
}

// ExistsContext distinguishes a missing blob from authorization and transport failures.
func (d *driver) ExistsContext(ctx context.Context, p string) (bool, error) {
	_, err := d.StatContext(ctx, p)
	if errors.Is(err, storagecore.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// ListContext returns immediate children in path order.
func (d *driver) ListContext(ctx context.Context, p string) ([]storagecore.Entry, error) {
	ctx = normalizeContext(ctx)
	name, key, err := d.logical(ctx, p, true)
	if err != nil {
		return nil, err
	}
	root, err := d.StatContext(ctx, name)
	if err != nil {
		return nil, err
	}
	if !root.IsDir {
		return nil, fmt.Errorf("%w: Azure Blob path is not a directory", storagecore.ErrForbidden)
	}
	return d.list(ctx, name, key)
}

// list uses the provider delimiter to avoid paging through every descendant.
func (d *driver) list(ctx context.Context, parent, key string) ([]storagecore.Entry, error) {
	prefix := key
	if prefix != "" {
		prefix += "/"
	}
	pager := d.container.NewListBlobsHierarchyPager("/", &container.ListBlobsHierarchyOptions{Prefix: &prefix})
	entries := make(map[string]storagecore.Entry)
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, wrapError(err)
		}
		if page.Segment == nil {
			continue
		}
		for _, child := range page.Segment.BlobPrefixes {
			if err := addChild(entries, prefix, parent, strings.TrimSuffix(value(child.Name), "/"), 0, true); err != nil {
				return nil, err
			}
		}
		for _, child := range page.Segment.BlobItems {
			if value(child.Name) == prefix {
				continue
			}
			var size int64
			if child.Properties != nil {
				size = value(child.Properties.ContentLength)
			}
			if err := addChild(entries, prefix, parent, value(child.Name), size, false); err != nil {
				return nil, err
			}
		}
	}
	result := make([]storagecore.Entry, 0, len(entries))
	for _, child := range entries {
		result = append(result, child)
	}
	slices.SortFunc(result, func(a, b storagecore.Entry) int { return strings.Compare(a.Path, b.Path) })
	return result, nil
}

// addChild rejects opaque keys that would alias another logical path.
func addChild(entries map[string]storagecore.Entry, prefix, parent, key string, size int64, dir bool) error {
	leaf, ok := strings.CutPrefix(key, prefix)
	if !ok || leaf == "" || strings.Contains(leaf, "/") {
		return fmt.Errorf("%w: Azure Blob key %q is not a logical child", storagecore.ErrUnsupported, key)
	}
	if err := storagecore.ValidateEntryPath(leaf); err != nil {
		return err
	}
	name := storagecore.JoinPrefix(parent, leaf)
	if previous, found := entries[name]; !found || previous.IsDir {
		entries[name] = storagecore.Entry{Path: name, Size: size, IsDir: dir}
	}
	return nil
}

// ListPageContext applies shared offset pagination to the current listing.
func (d *driver) ListPageContext(ctx context.Context, p string, offset, limit int) (storagecore.ListPageResult, error) {
	entries, err := d.ListContext(ctx, p)
	if err != nil {
		return storagecore.ListPageResult{}, err
	}
	return storagecore.PaginateEntries(entries, offset, limit), nil
}

// WalkContext visits a file or recursively visits the descendants of a directory.
func (d *driver) WalkContext(ctx context.Context, p string, fn func(storagecore.Entry) error) error {
	ctx = normalizeContext(ctx)
	root, err := d.StatContext(ctx, p)
	if err != nil {
		return err
	}
	if !root.IsDir {
		return fn(root)
	}
	return d.walkDir(ctx, root.Path, fn)
}

// walkDir avoids retaining an entire tree during a logical walk.
func (d *driver) walkDir(ctx context.Context, p string, fn func(storagecore.Entry) error) error {
	children, err := d.list(ctx, p, storagecore.JoinPrefix(d.prefix, p))
	if err != nil {
		return err
	}
	for _, child := range children {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := fn(child); err != nil {
			return err
		}
		if child.IsDir {
			if err := d.walkDir(ctx, child.Path, fn); err != nil {
				return err
			}
		}
	}
	return nil
}

// CopyContext copies one blob using a bounded stream and preserves portable metadata.
func (d *driver) CopyContext(ctx context.Context, src, dst string) error {
	_, err := d.CopyMoveFileContext(ctx, src, dst)
	return err
}

// CopyMoveFileContext copies the observed contents and returns the source ETag.
func (d *driver) CopyMoveFileContext(ctx context.Context, src, dst string) (string, error) {
	source, _, err := d.logical(ctx, src, false)
	if err != nil {
		return "", err
	}
	target, _, err := d.logical(ctx, dst, false)
	if err != nil {
		return "", err
	}
	if source == target {
		entry, err := d.StatContext(ctx, source)
		if err == nil && entry.IsDir {
			return "", storagecore.ErrUnsupported
		}
		return "", err
	}
	input, err := d.OpenObjectContext(ctx, source, storagecore.OpenObjectOptions{})
	if err != nil {
		return "", err
	}
	if input.Info.ETag == "" {
		return "", errors.Join(storagecore.ErrUnsupported, input.Close())
	}
	_, err = d.PutObjectContext(ctx, target, input, storagecore.PutObjectOptions{
		Size: input.Info.Size, Metadata: input.Info.Metadata,
	})
	return input.Info.ETag, errors.Join(err, input.Close())
}

// DeleteMoveFileContext deletes the source only if its observed revision still matches.
func (d *driver) DeleteMoveFileContext(ctx context.Context, src, revision string) error {
	_, key, err := d.logical(ctx, src, false)
	if err != nil {
		return err
	}
	if revision == "" {
		return storagecore.ErrConflict
	}
	_, err = d.container.NewBlobClient(key).Delete(normalizeContext(ctx), &blob.DeleteOptions{
		AccessConditions: ifMatch(revision),
	})
	return wrapError(err)
}

// MoveContext copies then conditionally deletes a file or directory tree.
func (d *driver) MoveContext(ctx context.Context, src, dst string) error {
	source, _, err := d.logical(ctx, src, false)
	if err != nil {
		return err
	}
	target, _, err := d.logical(ctx, dst, false)
	if err != nil {
		return err
	}
	entry, err := d.StatContext(ctx, source)
	if err != nil || source == target {
		return err
	}
	if entry.IsDir {
		return storagecore.MoveDirContext(ctx, d, source, target)
	}
	revision, err := d.CopyMoveFileContext(ctx, source, target)
	if err != nil {
		return err
	}
	return d.DeleteMoveFileContext(ctx, source, revision)
}

// URLContext returns a short-lived read SAS when an account key is available.
func (d *driver) URLContext(ctx context.Context, p string) (string, error) {
	_, key, err := d.logical(ctx, p, false)
	if err != nil {
		return "", err
	}
	if !d.signURLs {
		return "", storagecore.ErrUnsupported
	}
	client := d.container.NewBlobClient(key)
	signed, err := client.GetSASURL(sas.BlobPermissions{Read: true}, time.Now().UTC().Add(15*time.Minute), nil)
	if err != nil {
		return "", fmt.Errorf("%w: Azure Blob URL requires an account key: %v", storagecore.ErrUnsupported, err)
	}
	return signed, nil
}

// ifMatch sends an ETag condition only when one was requested.
func ifMatch(etag string) *blob.AccessConditions {
	if etag == "" {
		return nil
	}
	tag := azcore.ETag(etag)
	return &blob.AccessConditions{ModifiedAccessConditions: &blob.ModifiedAccessConditions{IfMatch: &tag}}
}

// wrapError translates Azure response statuses while preserving the original error.
func wrapError(err error) error {
	var response *azcore.ResponseError
	if !errors.As(err, &response) {
		return err
	}
	var kind error
	switch response.StatusCode {
	case http.StatusNotFound:
		kind = storagecore.ErrNotFound
	case http.StatusUnauthorized, http.StatusForbidden:
		kind = storagecore.ErrForbidden
	case http.StatusConflict, http.StatusPreconditionFailed:
		kind = storagecore.ErrConflict
	default:
		return err
	}
	return fmt.Errorf("%w: %w", kind, err)
}

// value projects optional SDK fields onto their portable zero values.
func value[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}
