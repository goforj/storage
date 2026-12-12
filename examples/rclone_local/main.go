// Command rclone_local demonstrates rclone storage backed by a local remote.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"goforj.dev/storage"
	"goforj.dev/storage/driver/rclonestorage"
)

const inlineConfig = `
[localfs]
type = local
`

// main builds an inline local rclone remote and demonstrates a write/read round trip.
func main() {
	if err := run(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// run keeps temporary storage alive until the write and read finish.
func run(ctx context.Context) (err error) {
	// A temporary backend keeps the runnable example from leaving files behind.
	root, err := os.MkdirTemp("", "rclone-local-*")
	if err != nil {
		return fmt.Errorf("temp dir: %w", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(root)) }()

	// Keep the demo files under sandbox inside the configured remote.
	cfg := storage.Config{
		Default: "rclone",
		Disks: map[storage.DiskName]storage.DriverConfig{
			"rclone": rclonestorage.Config{
				Remote:           fmt.Sprintf("localfs:%s", root),
				Prefix:           "sandbox",
				RcloneConfigData: inlineConfig,
			},
		},
	}

	mgr, err := storage.New(ctx, cfg)
	if err != nil {
		return fmt.Errorf("manager: %w", err)
	}
	defer func() { err = errors.Join(err, mgr.Close()) }()

	fs := mgr.Default()

	if err := fs.Put(ctx, "folder/file.txt", []byte("hello rclone local")); err != nil {
		return fmt.Errorf("put: %w", err)
	}
	data, err := fs.Get(ctx, "folder/file.txt")
	if err != nil {
		return fmt.Errorf("get: %w", err)
	}
	fmt.Printf("read back: %s\n", data)
	return nil
}
