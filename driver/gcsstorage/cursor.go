package gcsstorage

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"os"
	"slices"
	"strings"

	"cloud.google.com/go/storage"
	"google.golang.org/api/option"
	storageapi "google.golang.org/api/storage/v1"

	"github.com/goforj/storage/storagecore"
)

// ListCursorPage returns immediate children from one GCS response.
func (d *driver) ListCursorPage(ctx context.Context, p, cursor string, limit int) (storagecore.CursorPage, error) {
	ctx = normalizeContext(ctx)
	if err := d.closedError(); err != nil {
		return storagecore.CursorPage{}, err
	}
	if err := ctx.Err(); err != nil {
		return storagecore.CursorPage{}, err
	}
	if limit < 1 || limit > 1000 {
		return storagecore.CursorPage{}, fmt.Errorf("%w: GCS cursor page limit must be between 1 and 1000", storagecore.ErrForbidden)
	}

	prefix, err := d.key(p)
	if err != nil {
		return storagecore.CursorPage{}, err
	}
	if prefix != "" {
		prefix += "/"
	}
	page, err := d.client.ListObjectsPage(ctx, d.bucket, prefix, cursor, limit)
	if err != nil {
		return storagecore.CursorPage{}, wrapError(err)
	}
	if err := ctx.Err(); err != nil {
		return storagecore.CursorPage{}, err
	}
	if page == nil {
		return storagecore.CursorPage{}, fmt.Errorf("storage: GCS returned no listing response")
	}
	entryCount := len(page.Items) + len(page.Prefixes)
	if entryCount > limit {
		return storagecore.CursorPage{}, fmt.Errorf("storage: GCS returned more items than the cursor page limit")
	}
	if page.NextPageToken != "" && page.NextPageToken == cursor {
		return storagecore.CursorPage{}, fmt.Errorf("storage: GCS cursor listing did not advance")
	}

	entries := make([]storagecore.Entry, 0, entryCount)
	for _, directory := range page.Prefixes {
		entry, err := d.cursorEntry(prefix, directory, 0, true)
		if err != nil {
			return storagecore.CursorPage{}, err
		}
		entries = append(entries, entry)
	}
	for _, object := range page.Items {
		if object == nil || object.Size > math.MaxInt64 {
			return storagecore.CursorPage{}, fmt.Errorf("storage: invalid GCS listing item")
		}
		if prefix != "" && object.Name == prefix {
			continue
		}
		entry, err := d.cursorEntry(prefix, object.Name, int64(object.Size), false)
		if err != nil {
			return storagecore.CursorPage{}, err
		}
		entries = append(entries, entry)
	}
	slices.SortStableFunc(entries, func(a, b storagecore.Entry) int {
		return strings.Compare(a.Path, b.Path)
	})
	return storagecore.CursorPage{Entries: entries, NextCursor: page.NextPageToken}, nil
}

// cursorEntry rejects names that cannot round-trip as immediate children of the requested directory.
func (d *driver) cursorEntry(prefix, name string, size int64, directory bool) (storagecore.Entry, error) {
	rawChild, matches := strings.CutPrefix(name, prefix)
	child, hasSlash := strings.CutSuffix(rawChild, "/")
	if !matches || hasSlash != directory || child == "" || strings.Contains(child, "/") {
		return storagecore.Entry{}, fmt.Errorf("%w: GCS listing name %q is not an immediate child", storagecore.ErrUnsupported, name)
	}
	logical := d.stripPrefix(prefix + child)
	if err := storagecore.ValidateEntryPath(logical); err != nil {
		return storagecore.Entry{}, err
	}
	return storagecore.Entry{Path: logical, Size: size, IsDir: directory}, nil
}

// ListObjectsPage uses the JSON API because the higher-level pager can fetch multiple responses to fill one page.
func (c realGCSClient) ListObjectsPage(ctx context.Context, bucket, prefix, cursor string, limit int) (*storageapi.Objects, error) {
	call := c.json.Objects.List(bucket).
		Prefix(prefix).
		Delimiter("/").
		MaxResults(int64(limit)).
		Fields("nextPageToken,prefixes,items(name,size)").
		Context(ctx)
	if cursor != "" {
		call.PageToken(cursor)
	}
	return call.Do()
}

// cursorClientOptions mirrors the endpoint and authentication choices of the storage SDK.
func cursorClientOptions(explicitEndpoint string, opts []option.ClientOption) ([]option.ClientOption, error) {
	host := os.Getenv("STORAGE_EMULATOR_HOST")
	if host == "" {
		return append([]option.ClientOption{option.WithScopes(storage.ScopeFullControl, storageapi.CloudPlatformScope)}, opts...), nil
	}

	// The SDK lets a configured endpoint override the emulator address and disables authentication in emulator mode.
	endpoint := explicitEndpoint
	if endpoint == "" {
		if !strings.Contains(host, "://") {
			host = "http://" + host
		}
		parsed, err := url.Parse(host)
		if err != nil {
			return nil, fmt.Errorf("storage: invalid GCS emulator endpoint: %w", err)
		}
		parsed.Path = "/storage/v1/"
		parsed.RawPath = ""
		endpoint = parsed.String()
	}
	return []option.ClientOption{option.WithEndpoint(endpoint), option.WithoutAuthentication()}, nil
}
