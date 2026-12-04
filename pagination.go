package storage

import "context"

// ListPage returns one offset-based page of immediate children under path.
// It uses the driver's paging method when available and otherwise pages the result of List.
// The limit bounds the returned entries. A driver may still fetch the full listing.
// Use [cursor pagination](#cursor-pagination) to fetch one provider page on S3 or GCS.
// @group Directories
//
// Example: list one child at a time
//
//	disk, err := storage.Build(context.Background(), memorystorage.Config{})
//	if err != nil {
//		log.Fatal(err)
//	}
//	if err := disk.Put(context.Background(), "docs/a.txt", []byte("a")); err != nil {
//		log.Fatal(err)
//	}
//	if err := disk.Put(context.Background(), "docs/b.txt", []byte("b")); err != nil {
//		log.Fatal(err)
//	}
//
//	for offset := 0; ; {
//		page, err := storage.ListPage(context.Background(), disk, "docs", offset, 1)
//		if err != nil {
//			log.Fatal(err)
//		}
//		for _, entry := range page.Entries {
//			fmt.Println(entry.Path)
//			// docs/a.txt
//			// docs/b.txt
//		}
//
//		// A full page can also be the last page.
//		if !page.HasMore {
//			break
//		}
//		offset += len(page.Entries)
//	}
func ListPage(ctx context.Context, disk Storage, path string, offset, limit int) (ListPageResult, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return ListPageResult{}, err
	}
	if paged, ok := disk.(PagedStorage); ok {
		return paged.ListPage(ctx, path, offset, limit)
	}
	entries, err := disk.List(ctx, path)
	if err != nil {
		return ListPageResult{}, err
	}
	return PaginateEntries(entries, offset, limit), nil
}

// ListCursorPage returns one provider-backed page. Pass an empty cursor to start.
// It returns ErrUnsupported when the selected disk has no cursor support.
// @group GoDoc
func ListCursorPage(ctx context.Context, disk Storage, path, cursor string, limit int) (CursorPage, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return CursorPage{}, err
	}
	paged, ok := disk.(CursorStorage)
	if !ok {
		return CursorPage{}, ErrUnsupported
	}
	return paged.ListCursorPage(ctx, path, cursor, limit)
}
