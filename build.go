package storage

import (
	"context"
	"fmt"
)

// Build opens a standalone disk from a driver configuration. Close it when you finish using it.
//
// If you implement a custom driver or test double, add `Close() error`. Return `nil` when the disk has no resources to release.
// @group Construction
//
// Example: build a standalone disk
//
//	disk, err := storage.Build(memorystorage.Config{})
//	if err != nil {
//		log.Fatal(err)
//	}
//	defer disk.Close()
//
//	if err := disk.Put("notes/hello.txt", []byte("hello")); err != nil {
//		log.Fatal(err)
//	}
func Build(cfg DriverConfig) (Storage, error) {
	return BuildContext(context.Background(), cfg)
}

// BuildContext constructs a single storage backend from a typed driver config
// using the caller-provided context.
// @group Context
//
// Example: honor a canceled setup context
//
//	ctx, cancel := context.WithCancel(context.Background())
//	cancel()
//	_, err := storage.BuildContext(ctx, memorystorage.Config{})
//	fmt.Println(errors.Is(err, context.Canceled))
//	// Output: true
func BuildContext(ctx context.Context, cfg DriverConfig) (Storage, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	name, resolved, err := resolveDriverConfig(cfg)
	if err != nil {
		return nil, err
	}
	factory, ok := lookupDriver(name)
	if !ok {
		return nil, errUnknownDriver(name)
	}
	store, err := factory(ctx, resolved)
	if err != nil {
		return nil, err
	}
	if isNil(store) {
		return nil, fmt.Errorf("storage: driver %q returned a nil store", name)
	}
	return store, nil
}
