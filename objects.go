package storage

import "github.com/goforj/storage/storagecore"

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
//		log.Fatalf("build S3 disk: %v", err)
//	}
//
//	objects, err := storage.Objects(disk)
//	if err != nil {
//		log.Fatalf("open object streaming API: %v", err)
//	}
//
//	// A sized upload requires the exact byte count before the reader is consumed.
//	body := strings.NewReader("hello from storage")
//	info, err := objects.PutObject(ctx, "stream.txt", body, storagecore.PutObjectOptions{
//		Size: body.Size(),
//	})
//	if err != nil {
//		log.Fatalf("upload object: %v", err)
//	}
//	fmt.Println(info.Key, info.Size)
//	// stream.txt 18
func Objects(disk Storage) (storagecore.ObjectStorage, error) {
	return storagecore.Objects(disk)
}
