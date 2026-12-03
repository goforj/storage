package s3storage

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/goforj/storage/storagecore"
)

// TestEntryMutationValidation rejects invalid or canceled operations before requesting S3.
func TestEntryMutationValidation(t *testing.T) {
	disk := &driver{}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	for _, test := range []struct {
		call func() error
		want error
	}{
		{func() error { return disk.DeleteEntry(ctx, storagecore.Entry{Path: "report"}) }, context.Canceled},
		{func() error { return disk.MoveEntry(ctx, storagecore.Entry{Path: "report"}, "archive") }, context.Canceled},
		{func() error { return disk.DeleteEntry(t.Context(), storagecore.Entry{Path: "../outside"}) }, storagecore.ErrForbidden},
		{func() error { return disk.MoveEntry(t.Context(), storagecore.Entry{Path: "../outside"}, "archive") }, storagecore.ErrForbidden},
		{func() error { return disk.MoveEntry(t.Context(), storagecore.Entry{Path: "report"}, "../outside") }, storagecore.ErrForbidden},
		{func() error { return disk.MoveEntry(t.Context(), storagecore.Entry{Path: "report"}, "") }, storagecore.ErrForbidden},
	} {
		if err := test.call(); !errors.Is(err, test.want) {
			t.Errorf("mutation returned %v, want %v", err, test.want)
		}
	}
}

// TestMoveEntryKeepsSourceIfNoCopyOccurs verifies that a same-path move or failed copy never deletes the source.
func TestMoveEntryKeepsSourceIfNoCopyOccurs(t *testing.T) {
	copyErr := errors.New("copy failed")
	client := &fakeS3{headOK: true, copyErr: copyErr}
	disk := &driver{client: client, bucket: "bucket"}
	entry := storagecore.Entry{Path: "report"}
	if err := disk.MoveEntry(t.Context(), entry, "./report"); err != nil {
		t.Fatal(err)
	}
	if err := disk.MoveEntry(t.Context(), entry, "archive"); !errors.Is(err, copyErr) {
		t.Fatalf("move failed with %v, want %v", err, copyErr)
	}
	if len(client.copyInputs) != 1 || len(client.deleteInputs) != 0 {
		t.Fatalf("unexpected number of copies %d or deletes %d", len(client.copyInputs), len(client.deleteInputs))
	}
}

// TestMoveDirectoryEntryRollback verifies S3 receives distinct delete keys for both destination kinds.
func TestMoveDirectoryEntryRollback(t *testing.T) {
	copyErr := errors.New("copy failed")
	source := &s3.ListObjectsV2Output{Contents: []types.Object{
		{Key: aws.String("scope/src/pair")},
		{Key: aws.String("scope/src/pair/child")},
	}}
	client := &fakeS3{
		copyErr: copyErr,
		headByKey: map[string]*s3.HeadObjectOutput{
			"scope/src/pair": {ETag: aws.String("revision")},
		},
		listSeq: []*s3.ListObjectsV2Output{source, {}, source},
	}
	disk := &driver{client: client, bucket: "bucket", prefix: "scope"}
	err := disk.MoveEntry(t.Context(), storagecore.Entry{Path: "src", IsDir: true}, "dst")
	if !errors.Is(err, copyErr) {
		t.Fatalf("move error = %v, want %v", err, copyErr)
	}
	var keys []string
	for _, input := range client.deleteInputs {
		keys = append(keys, aws.ToString(input.Key))
	}
	want := []string{"scope/dst/pair", "scope/dst/pair/", "scope/dst/"}
	if !slices.Equal(keys, want) {
		t.Fatalf("rollback keys = %q, want %q", keys, want)
	}
}

// TestExplicitDirectoryProbeFailures reports source listing errors and rejects a bad provider response before writing.
func TestExplicitDirectoryProbeFailures(t *testing.T) {
	failed := errors.New("list failed")
	client := &fakeS3{listErr: failed}
	disk := &driver{client: client, bucket: "bucket", prefix: "scope"}
	entry := storagecore.Entry{Path: "src", IsDir: true}
	if err := disk.MoveEntry(t.Context(), entry, "dst"); !errors.Is(err, failed) {
		t.Fatalf("move returned %v, want listing error", err)
	}

	for _, tc := range []struct {
		page *s3.ListObjectsV2Output
		want string
	}{
		{&s3.ListObjectsV2Output{Contents: []types.Object{{Key: aws.String("scope/outside/report")}}}, "outside"},
		{&s3.ListObjectsV2Output{IsTruncated: aws.Bool(true)}, "did not advance"},
	} {
		provider := &fakeS3{listSeq: []*s3.ListObjectsV2Output{
			{Contents: []types.Object{{Key: aws.String("scope/src/")}}}, {}, tc.page,
		}}
		disk := &driver{client: provider, bucket: "bucket", prefix: "scope"}
		err := disk.MoveEntry(t.Context(), entry, "dst")
		if err == nil || !strings.Contains(err.Error(), tc.want) || len(provider.putInputs) != 0 || len(provider.deleteInputs) != 0 {
			t.Fatalf("move returned %v, with %d writes and %d deletes", err, len(provider.putInputs), len(provider.deleteInputs))
		}
	}
}
