// Command rclone_local demonstrates rclone storage backed by a local remote.
package main

import (
	"errors"
	"fmt"
	"log"
	"os"

	"github.com/goforj/storage"
	"github.com/goforj/storage/driver/rclonestorage"
)

const inlineConfig = `
[localfs]
type = local
`

// main builds an inline local rclone remote and demonstrates a write/read round trip.
func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

// run keeps temporary storage alive until the write and read finish.
func run() (err error) {
	// A temporary backend keeps the runnable example from leaving files behind.
	root, err := os.MkdirTemp("", "rclone-local-*")
	if err != nil {
		return fmt.Errorf("temp dir: %w", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(root)) }()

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

	mgr, err := storage.New(cfg)
	if err != nil {
		return fmt.Errorf("manager: %w", err)
	}
	defer func() { err = errors.Join(err, mgr.Close()) }()
	fs := mgr.Default()

	if err := fs.Put("folder/file.txt", []byte("hello rclone local")); err != nil {
		return fmt.Errorf("put: %w", err)
	}
	data, err := fs.Get("folder/file.txt")
	if err != nil {
		return fmt.Errorf("get: %w", err)
	}
	fmt.Printf("read back: %s\n", data)
	return nil
}
