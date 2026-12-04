package azureblobstorage

import (
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/container"
	"github.com/goforj/storage/storagecore"
)

// azureMoveTree gives directory moves a lossless view of the source namespace.
type azureMoveTree struct {
	*driver
}

// Walk rejects source keys the logical file and directory API cannot represent.
func (d azureMoveTree) Walk(ctx context.Context, name string, visit func(storagecore.Entry) error) error {
	prefix := storagecore.JoinPrefix(d.prefix, name) + "/"
	pager := d.container.NewListBlobsFlatPager(&container.ListBlobsFlatOptions{
		Prefix:  &prefix,
		Include: container.ListBlobsInclude{Metadata: true},
	})
	kinds := make(map[string]bool)
	record := func(entry storagecore.Entry) error {
		if dir, exists := kinds[entry.Path]; exists {
			if dir != entry.IsDir {
				return fmt.Errorf("%w: Azure Blob path %q is both a file and a directory", storagecore.ErrConflict, entry.Path)
			}
			return nil
		}
		kinds[entry.Path] = entry.IsDir
		return visit(entry)
	}
	for pager.More() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return wrapError(err)
		}
		if page.Segment == nil {
			continue
		}
		for _, blob := range page.Segment.BlobItems {
			key := value(blob.Name)
			relative, ok := strings.CutPrefix(key, prefix)
			if !ok {
				return fmt.Errorf("%w: Azure Blob key %q is outside the move source", storagecore.ErrUnsupported, key)
			}
			directory := strings.HasSuffix(key, "/")
			if directory && (blob.Properties == nil || blob.Properties.ContentLength == nil ||
				*blob.Properties.ContentLength != 0 || !isDirectoryMarker(blob.Metadata)) {
				return fmt.Errorf("%w: Azure Blob key %q is not an empty directory marker", storagecore.ErrConflict, key)
			}
			if relative == "" {
				continue
			}
			relative = strings.TrimSuffix(relative, "/")
			if relative == "" {
				return fmt.Errorf("%w: Azure Blob key %q has an empty path component", storagecore.ErrUnsupported, key)
			}
			if err := storagecore.ValidateEntryPath(relative); err != nil {
				return err
			}
			logical := storagecore.JoinPrefix(name, relative)
			var size int64
			if blob.Properties != nil {
				size = value(blob.Properties.ContentLength)
			}
			if err := record(storagecore.Entry{Path: logical, Size: size, IsDir: directory}); err != nil {
				return err
			}
			for parent := path.Dir(logical); parent != name; parent = path.Dir(parent) {
				if alreadyDirectory := kinds[parent]; alreadyDirectory {
					break
				}
				if err := record(storagecore.Entry{Path: parent, IsDir: true}); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
