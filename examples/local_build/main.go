// Command local_build demonstrates direct construction of a local storage disk.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"goforj.dev/storage/driver/localstorage"
)

// main constructs an isolated local disk and demonstrates a write/read round trip.
func main() {
	if err := run(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// run keeps temporary storage alive until the write and read finish.
func run(ctx context.Context) (err error) {
	root, err := os.MkdirTemp("", "storage-local-build-*")
	if err != nil {
		return fmt.Errorf("temp dir: %w", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(root)) }()

	disk, err := localstorage.New(ctx, localstorage.Config{
		Root:   root,
		Prefix: "scratch",
	})
	if err != nil {
		return fmt.Errorf("build disk: %w", err)
	}
	defer func() { err = errors.Join(err, disk.Close()) }()

	if err := disk.Put(ctx, "hello.txt", []byte("hello from local storage")); err != nil {
		return fmt.Errorf("put: %w", err)
	}

	data, err := disk.Get(ctx, "hello.txt")
	if err != nil {
		return fmt.Errorf("get: %w", err)
	}

	fmt.Printf("read back: %s\n", data)
	return nil
}
