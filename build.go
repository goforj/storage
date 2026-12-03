package storage

import (
	"context"
	"fmt"
)

// Build opens a standalone disk using ctx for setup.
// @group Construction
//
// Example: open a disk with a deadline
//
//	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
//	defer cancel()
//	disk, err := storage.Build(ctx, memorystorage.Config{})
//	if err != nil {
//		log.Fatal(err)
//	}
//	defer disk.Close()
//
//	if err := disk.Put(ctx, "notes/hello.txt", []byte("hello")); err != nil {
//		log.Fatal(err)
//	}
func Build(ctx context.Context, cfg DriverConfig) (Storage, error) {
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
