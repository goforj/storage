package storage

import "goforj.dev/storage/storagecore"

// Objects returns a driver's streaming object capability. Each streaming call
// takes its own context. Unsupported drivers return ErrUnsupported.
//
// Download with OpenObject and close the returned reader. Upload with
// PutObject and pass the reader's exact byte count. WalkObjects
// visits objects one provider page at a time. For a direct driver handle, call
// storagecore.Objects.
//
// Use the [backup example](examples/backup/README.md) to start RustFS before running this upload.
// @group Streaming
//
// Example: stream an upload into the RustFS bucket from the backup demo
//
//	// Run the RustFS backup demo first to create the bucket.
//	ctx := context.Background()
//	disk, err := storage.Build(ctx, s3storage.Config{
//		Bucket:          "storage-demo",
//		Region:          "us-east-1",
//		Endpoint:        "http://127.0.0.1:19000",
//		UsePathStyle:    true,
//		AccessKeyID:     "storage-demo",
//		SecretAccessKey: "storage-demo-password",
//	})
//	if err != nil {
//		return fmt.Errorf("build S3 disk: %w", err)
//	}
//
//	objects, err := storage.Objects(disk)
//	if err != nil {
//		return fmt.Errorf("open object streaming API: %w", err)
//	}
//
//	// A sized upload requires the exact byte count before the reader is consumed.
//	body := strings.NewReader("hello from storage")
//	info, err := objects.PutObject(ctx, "stream.txt", body, storagecore.PutObjectOptions{
//		Size: body.Size(),
//	})
//	if err != nil {
//		return fmt.Errorf("upload object: %w", err)
//	}
//	fmt.Println(info.Key, info.Size)
//	// stream.txt 18
func Objects(disk Storage) (storagecore.ObjectStorage, error) {
	return storagecore.Objects(disk)
}
