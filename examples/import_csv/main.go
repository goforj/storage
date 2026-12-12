// Command import_csv streams an HTTP export to the RustFS fixture from the backup example.
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	"goforj.dev/storage"
	"goforj.dev/storage/driver/s3storage"
)

// main imports one HTTP response with a deadline for the transfer.
func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: import_csv <export URL>")
		os.Exit(1)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)

	err := run(ctx, os.Args[1])
	cancel()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// run connects the import to the same RustFS bucket as the backup demo.
func run(ctx context.Context, sourceURL string) (err error) {
	cfg := s3storage.Config{
		Bucket:          "storage-demo",
		Endpoint:        "http://127.0.0.1:19000",
		Region:          "us-east-1",
		AccessKeyID:     "storage-demo",
		SecretAccessKey: "storage-demo-password",
		UsePathStyle:    true,
	}
	if err := s3storage.PrepareBucket(ctx, cfg); err != nil {
		return err
	}
	disk, err := storage.Build(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, disk.Close()) }()
	return importCSV(ctx, disk, sourceURL)
}

// importCSV can write to any disk that supports streaming uploads.
func importCSV(ctx context.Context, disk storage.Storage, sourceURL string) (err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sourceURL, nil)
	if err != nil {
		return err
	}
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, response.Body.Close()) }()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("export returned HTTP %d", response.StatusCode)
	}

	// Pass the response body through so the app can store the export without buffering it all.
	return storage.WriteStream(ctx, disk, "exports/orders.csv", response.Body)
}
