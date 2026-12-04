package s3storage

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/goforj/storage/storagecore"
)

// TestAWSMultipartCopyAndMove exercises the large-object path against a disposable, versioned AWS S3 bucket.
// Set STORAGE_AWS_TEST_BUCKET and AWS_REGION, configure the SDK's credential chain, and run:
//
//	go -C driver/s3storage test -run '^TestAWSMultipartCopyAndMove$' -count=1 -timeout=45m
//
// The test needs permission to read bucket versioning, copy and tag objects, list object versions,
// and delete versions under its random storage-acceptance prefix. It transfers roughly 15 GiB.
func TestAWSMultipartCopyAndMove(t *testing.T) {
	bucket := os.Getenv("STORAGE_AWS_TEST_BUCKET")
	if bucket == "" {
		t.Skip("set STORAGE_AWS_TEST_BUCKET to a disposable versioned AWS S3 bucket")
	}
	t.Setenv("AWS_IGNORE_CONFIGURED_ENDPOINT_URLS", "true")

	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Minute)
	defer cancel()
	prefix := "storage-acceptance/" + rand.Text()
	store, err := New(ctx, Config{Bucket: bucket, Region: os.Getenv("AWS_REGION"), Prefix: prefix})
	if err != nil {
		t.Fatal(err)
	}
	disk := store.(*driver)
	client := disk.client.(*s3.Client)
	versioning, err := client.GetBucketVersioning(ctx, &s3.GetBucketVersioningInput{Bucket: aws.String(bucket)})
	if err != nil {
		t.Fatal(err)
	}
	if versioning.Status != types.BucketVersioningStatusEnabled {
		t.Fatal("the test bucket must have versioning enabled")
	}
	t.Logf("fixture prefix: %s/", prefix)
	t.Cleanup(func() { cleanupAWSAcceptanceVersions(t, client, bucket, prefix+"/") })

	const size = 5<<30 + 1<<20
	want := sha256.New()
	// Random bytes make the digest sensitive to reordered ranges without keeping the object in memory.
	fixture := io.TeeReader(io.LimitReader(rand.Reader, size), want)
	writer := *disk
	writer.client = awsAcceptanceFixtureClient{client}
	if err := writer.WriteStream(ctx, "source", fixture); err != nil {
		t.Fatalf("upload large fixture: %v", err)
	}
	source := prefix + "/source"
	if _, err := client.PutObjectTagging(ctx, &s3.PutObjectTaggingInput{
		Bucket: aws.String(bucket), Key: aws.String(source),
		Tagging: &types.Tagging{TagSet: []types.Tag{{Key: aws.String("purpose"), Value: aws.String("multipart acceptance")}}},
	}); err != nil {
		t.Fatalf("tag large fixture: %v", err)
	}

	if err := disk.Copy(ctx, "source", "copy"); err != nil {
		t.Fatalf("copy large fixture: %v", err)
	}
	assertAWSAcceptanceCopy(t, ctx, disk, client, "copy", size, want.Sum(nil))
	if err := disk.Move(ctx, "source", "moved"); err != nil {
		t.Fatalf("move large fixture: %v", err)
	}
	assertAWSAcceptanceCopy(t, ctx, disk, client, "moved", size, want.Sum(nil))
	if _, err := disk.Stat(ctx, "source"); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("move source status = %v, want ErrNotFound", err)
	}

	checkAWSAcceptanceMoveConflict(t, ctx, disk, client)
}

// awsAcceptanceFixtureClient sets metadata only when creating the test fixture.
type awsAcceptanceFixtureClient struct {
	*s3.Client
}

// CreateMultipartUpload gives the fixture metadata that the copy must preserve.
func (client awsAcceptanceFixtureClient) CreateMultipartUpload(ctx context.Context, input *s3.CreateMultipartUploadInput, options ...func(*s3.Options)) (*s3.CreateMultipartUploadOutput, error) {
	input.ContentType = aws.String("application/x-storage-fixture")
	input.Metadata = map[string]string{"owner": "acceptance"}
	return client.Client.CreateMultipartUpload(ctx, input, options...)
}

// assertAWSAcceptanceCopy verifies the full content digest and the metadata of one copied object.
func assertAWSAcceptanceCopy(t *testing.T, ctx context.Context, disk *driver, client *s3.Client, name string, size int64, want []byte) {
	t.Helper()
	bucket, key := aws.String(disk.bucket), aws.String(disk.prefix+"/"+name)
	head, err := client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: bucket, Key: key})
	if err != nil {
		t.Fatalf("head %s: %v", name, err)
	}
	if aws.ToInt64(head.ContentLength) != size || aws.ToString(head.ContentType) != "application/x-storage-fixture" ||
		head.Metadata["owner"] != "acceptance" || aws.ToString(head.VersionId) == "" {
		t.Fatalf("%s has incorrect size, metadata, or version", name)
	}
	tags, err := client.GetObjectTagging(ctx, &s3.GetObjectTaggingInput{Bucket: bucket, Key: key, VersionId: head.VersionId})
	if err != nil {
		t.Fatalf("read %s tags: %v", name, err)
	}
	if len(tags.TagSet) != 1 || aws.ToString(tags.TagSet[0].Key) != "purpose" || aws.ToString(tags.TagSet[0].Value) != "multipart acceptance" {
		t.Fatalf("%s did not preserve the source tag", name)
	}
	body, err := disk.ReadStream(ctx, name)
	if err != nil {
		t.Fatalf("get %s: %v", name, err)
	}
	digest := sha256.New()
	n, readErr := io.Copy(digest, body)
	if err := errors.Join(readErr, body.Close()); err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	if n != size || !bytes.Equal(digest.Sum(nil), want) {
		t.Fatalf("%s content differs from the source (read %d bytes)", name, n)
	}
}

// checkAWSAcceptanceMoveConflict replaces source metadata between the copy and the delete steps.
func checkAWSAcceptanceMoveConflict(t *testing.T, ctx context.Context, disk *driver, client *s3.Client) {
	t.Helper()
	const name = "conflict-source"
	bucket, key := aws.String(disk.bucket), aws.String(disk.prefix+"/"+name)
	put := func(owner string) *s3.PutObjectOutput {
		t.Helper()
		result, err := client.PutObject(ctx, &s3.PutObjectInput{
			Bucket: bucket, Key: key, Body: strings.NewReader("stable content"),
			Metadata: map[string]string{"owner": owner}, ServerSideEncryption: types.ServerSideEncryptionAes256,
		})
		if err != nil {
			t.Fatalf("write conflict fixture: %v", err)
		}
		return result
	}
	original := put("original")
	revision, err := disk.CopyMoveFile(ctx, name, "conflict-copy")
	if err != nil {
		t.Fatalf("copy conflict fixture: %v", err)
	}
	replacement := put("replacement")
	if aws.ToString(original.ETag) == "" || aws.ToString(original.ETag) != aws.ToString(replacement.ETag) ||
		aws.ToString(original.VersionId) == aws.ToString(replacement.VersionId) {
		t.Fatal("metadata rewrite did not produce a new version with the same ETag")
	}
	if err := disk.DeleteMoveFile(ctx, name, revision); !errors.Is(err, storagecore.ErrConflict) {
		t.Fatalf("delete changed source = %v, want ErrConflict", err)
	}
	head, err := client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: bucket, Key: key})
	if err != nil {
		t.Fatalf("head replaced source: %v", err)
	}
	if aws.ToString(head.VersionId) != aws.ToString(replacement.VersionId) || head.Metadata["owner"] != "replacement" {
		t.Fatal("the replacement is no longer the current source")
	}
}

// cleanupAWSAcceptanceVersions removes only this run's object versions and delete markers.
func cleanupAWSAcceptanceVersions(t *testing.T, client *s3.Client, bucket, prefix string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 2*time.Minute)
	defer cancel()
	pages := s3.NewListObjectVersionsPaginator(client, &s3.ListObjectVersionsInput{
		Bucket: aws.String(bucket), Prefix: aws.String(prefix),
	})
	var objects []types.ObjectIdentifier
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			t.Errorf("list fixture versions under %s: %v", prefix, err)
			break
		}
		for _, version := range page.Versions {
			objects = append(objects, types.ObjectIdentifier{Key: version.Key, VersionId: version.VersionId})
		}
		for _, marker := range page.DeleteMarkers {
			objects = append(objects, types.ObjectIdentifier{Key: marker.Key, VersionId: marker.VersionId})
		}
	}
	for _, object := range objects {
		if !strings.HasPrefix(aws.ToString(object.Key), prefix) || aws.ToString(object.VersionId) == "" {
			t.Errorf("unexpected key or missing version in cleanup listing for %s", prefix)
			continue
		}
		if _, err := client.DeleteObject(ctx, &s3.DeleteObjectInput{
			Bucket: aws.String(bucket), Key: object.Key, VersionId: object.VersionId,
		}); err != nil {
			t.Errorf("delete fixture version under %s: %v", prefix, err)
		}
	}
}
