// Package s3storage provides an Amazon S3-compatible storagecore driver.
//
// # Copy limits
//
// Copy uses one CopyObject request. Limits vary by provider. Amazon S3 allows
// up to 5 GB per object in a single [CopyObject request].
//
// # Keys and downloads
//
// Streaming keys are relative to the disk prefix. They preserve dot segments
// and repeated slashes. Pin a download to an object version or ETag when you
// need to read a particular revision.
//
// # Uploads and retries
//
// Uploads accept optional metadata. The caller owns the reader. Use a seekable
// reader to let the SDK retry.
//
// HTTPS uploads with non-seekable readers support checksums. For a non-empty
// upload over plain HTTP with a non-seekable reader, set Config.UnsignedPayload.
// This also skips optional SDK checksum precomputation.
//
// Cancellation stops subsequent reads, including SDK prehashing. A reader
// blocked in Read must honor cancellation or be unblocked by its owner.
//
// [CopyObject request]: https://docs.aws.amazon.com/AmazonS3/latest/API/API_CopyObject.html
package s3storage
