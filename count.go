package storage

import (
	"context"
	"fmt"
)

type fileCounterWalker interface {
	Walk(p string, fn func(Entry) error) error
}

type fileCounterContextWalker interface {
	WalkContext(ctx context.Context, p string, fn func(Entry) error) error
}

// CountFiles returns the recursive count of non-directory entries under path.
//
// CountFiles uses Walk under the hood, so it works across drivers that support
// recursive traversal.
// @group Directories
//
// Example: count files on a disk
//
//	disk, err := storage.Build(memorystorage.Config{})
//	if err != nil {
//		log.Fatal(err)
//	}
//	if err := disk.Put("docs/readme.txt", []byte("hello")); err != nil {
//		log.Fatal(err)
//	}
//	if err := disk.Put("docs/archive/guide.txt", []byte("guide")); err != nil {
//		log.Fatal(err)
//	}
//	total, err := storage.CountFiles(disk, "docs")
//	if err != nil {
//		log.Fatal(err)
//	}
//	fmt.Println(total)
//	// Output: 2
func CountFiles(disk fileCounterWalker, p string) (int, error) {
	return CountFilesContext(context.Background(), disk, p)
}

// CountFilesContext returns the recursive count of non-directory entries under
// path using the caller-provided context.
// @group Context
func CountFilesContext(ctx context.Context, disk any, p string) (int, error) {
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
	if scoped, ok := disk.(interface{ WithContext(context.Context) Storage }); ok {
		bound := scoped.WithContext(ctx)
		if isNil(bound) {
			return 0, fmt.Errorf("storage: WithContext returned a nil storage")
		}
		if walker, ok := bound.(fileCounterWalker); ok {
			if err := walker.Walk(p, walk); err != nil {
				return 0, err
			}
			return count, nil
		}
	}
	if cs, ok := disk.(fileCounterContextWalker); ok {
		if err := cs.WalkContext(ctx, p, walk); err != nil {
			return 0, err
		}
		return count, nil
	}
	basic, ok := disk.(fileCounterWalker)
	if !ok {
		return 0, ErrUnsupported
	}
	if err := basic.Walk(p, walk); err != nil {
		return 0, err
	}
	return count, nil
}
