package storage

import (
	"context"
	"fmt"
)

type fileCounterWalker interface {
	Walk(ctx context.Context, p string, fn func(Entry) error) error
}

// CountFiles returns the recursive count of non-directory entries under path.
//
// CountFiles uses Walk under the hood, so it works across drivers that support
// recursive traversal.
// @group Directories
//
// Example: count files in nested folders
//
//	ctx := context.Background()
//	disk, err := storage.Build(ctx, memorystorage.Config{})
//	if err != nil {
//		log.Fatal(err)
//	}
//	defer disk.Close()
//
//	if err := disk.Put(ctx, "docs/readme.txt", []byte("hello")); err != nil {
//		log.Fatal(err)
//	}
//	if err := disk.Put(ctx, "docs/archive/guide.txt", []byte("guide")); err != nil {
//		log.Fatal(err)
//	}
//
//	total, err := storage.CountFiles(ctx, disk, "docs")
//	if err != nil {
//		log.Fatal(err)
//	}
//	fmt.Println(total)
//	// Output: 2
func CountFiles(ctx context.Context, disk fileCounterWalker, p string) (int, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if isNil(disk) {
		return 0, fmt.Errorf("storage: count files requires a non-nil disk")
	}
	var count int
	walk := func(entry Entry) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !entry.IsDir {
			count++
		}
		return nil
	}
	if err := disk.Walk(ctx, p, walk); err != nil {
		return 0, err
	}
	return count, nil
}
