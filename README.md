<p align="center">
  <img src="https://raw.githubusercontent.com/goforj/storage/main/docs/images/logo.png" width="300" alt="storage logo">
</p>

<p align="center">
  A fast, ergonomic, multi-driver storage library for Go.
</p>

<p align="center">
  <a href="https://pkg.go.dev/goforj.dev/storage"><img src="https://pkg.go.dev/badge/goforj.dev/storage.svg" alt="Go Reference"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue.svg" alt="License: MIT"></a>
  <a href="https://github.com/goforj/storage/actions/workflows/ci.yml"><img src="https://github.com/goforj/storage/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://golang.org"><img src="https://img.shields.io/badge/go-1.24%2F1.25%2F1.26+-blue?logo=go" alt="Go version"></a>
  <a href="https://codecov.io/gh/goforj/storage"><img src="https://codecov.io/gh/goforj/storage/graph/badge.svg?token=BPR5IIC5F9"/></a>
  <!-- goforj:release-badges:start -->
<img src="https://img.shields.io/github/v/tag/goforj/storage?label=version&sort=semver&filter=%21driver%2A" alt="Latest tag">
  <a href="https://github.com/goforj/storage/releases"><img src="https://img.shields.io/badge/dynamic/json?url=https%3A%2F%2Fraw.githubusercontent.com%2Fgoforj%2Fstorage%2Frelease-badges%2Frelease.json&amp;query=%24.count&amp;label=releases&amp;color=blue" alt="Published GitHub release count"></a>
<!-- goforj:release-badges:end -->
</p>

<!-- goforj:navigation:start -->
<p align="center">
  <a href="#quickstart">Quick Start</a> ·
  <a href="#use-a-disk-with-the-go-standard-library">Go filesystem</a> ·
  <a href="#install">Install</a> ·
  <a href="#driver-matrix">Drivers</a> ·
  <a href="#transfer-files">Transfers</a> ·
  <a href="#sign-requests-for-clients">Signed Requests</a> ·
  <a href="#testing-with-fakes">Testing</a> ·
  <a href="#benchmarks">Benchmarks</a> ·
  <a href="#api-index">API</a> ·
  <a href="#development">Development</a>
</p>
<!-- goforj:navigation:end -->

Read, write, and list files through one Go interface. Choose a driver for each disk. Use a local directory for development, or a remote backend such as S3 for shared storage. Use a manager when backups, uploads, and assets need separate disks.

## Quickstart

Write and read a file on a local disk. Open an existing Go module that uses Go 1.25.0 or newer, then add Storage and the local driver.

```sh
go get goforj.dev/storage goforj.dev/storage/driver/localstorage
```

```go
package main

import (
	"context"
	"fmt"
	"os"

	"goforj.dev/storage"
	"goforj.dev/storage/driver/localstorage"
)

// main reports failures after the example has released its resources.
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// run writes and reads a file on the local disk.
func run() error {
	ctx := context.Background()

	// The local driver creates the root directory if needed.
	disk, err := storage.Build(ctx, localstorage.Config{Root: "./data"})
	if err != nil {
		return fmt.Errorf("open local disk: %w", err)
	}
	defer disk.Close()

	// Paths are relative to the disk root, so this file lives under ./data.
	const path = "notes/hello.txt"
	if err := disk.Put(ctx, path, []byte("hello from storage")); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}

	body, err := disk.Get(ctx, path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	fmt.Println(string(body))
	// hello from storage
	return nil
}
```

### Use a disk with the Go standard library

The quick start wrote `notes/hello.txt`. With [storage.FS](#fs), you can find that file with `fs.Glob` and read it through the same interface that Go uses for embedded files.

Add `"io/fs"` to the imports. Insert these lines before `return nil` in `run` on a fresh disk.

```go
files := storage.FS(ctx, disk)
notes, err := fs.Glob(files, "notes/*.txt")
if err != nil {
	return err
}
fmt.Println(notes)
// [notes/hello.txt]
```

You can also load templates directly from the disk. Add `"text/template"` and `"strings"` to the imports and continue in the same function.

```go
if err := disk.Put(ctx, "mail/welcome.tmpl", []byte("Welcome, {{.}}!")); err != nil {
	return err
}
mail, err := template.ParseFS(files, "mail/*.tmpl")
if err != nil {
	return err
}
var message strings.Builder
if err := mail.ExecuteTemplate(&message, "welcome.tmpl", "Alice"); err != nil {
	return err
}
fmt.Println(message.String())
// Welcome, Alice!
```

The filesystem is read-only. Write through `disk` and keep it open while you use `files`. Paths start at `"."`, the disk root. The [runnable example](./examples/fs/main.go) uses an in-memory disk with `fs.Glob` and `fs.ReadFile`.

### Copy, move, and delete

Add these calls before `return nil` in `run`.

```go
// Work on a copy so the original stays in notes.
if err := disk.Copy(ctx, "notes/hello.txt", "notes/hello-copy.txt"); err != nil {
	return err
}
if err := disk.Move(ctx, "notes/hello-copy.txt", "archive/hello.txt"); err != nil {
	return err
}

// Read from the destination to verify the move before cleanup.
archived, err := disk.Get(ctx, "archive/hello.txt")
if err != nil {
	return err
}
fmt.Println("Archived copy:", string(archived))
// Archived copy: hello from storage

if err := disk.Delete(ctx, "archive/hello.txt"); err != nil {
	return err
}
```

Run the same [backup job](examples/backup/README.md) on a local disk or on RustFS through the S3 driver.

## Install

Add the Storage module and the driver you use. For S3, run the following command in your Go module.

```sh
go get goforj.dev/storage goforj.dev/storage/driver/s3storage
```

<a id="capability-matrix"></a>
<a id="file-transfers"></a>

## Driver Matrix

All drivers read and write byte slices and support [bounded reads](#getwithlimit). S3 and Azure Blob also support [streaming objects](#objects). Select a driver badge for its configuration reference.

| Driver | Use it for | File copy | File or directory move | Access URL |
| ---: | --- | --- | --- | --- |
| <a href="https://pkg.go.dev/goforj.dev/storage/driver/localstorage"><img src="https://img.shields.io/badge/local-4C8EDA?logo=files&logoColor=white" alt="local"></a> | Files on a local or mounted filesystem | Streamed, atomic replace | Native rename | Unsupported |
| <a href="https://pkg.go.dev/goforj.dev/storage/driver/memorystorage"><img src="https://img.shields.io/badge/memory-667085?logo=buffer&logoColor=white" alt="memory"></a> | In-process storage and application tests | In-memory clone | Atomic rekey for files. Directories use copy, then content-checked delete. | Unsupported |
| <a href="https://pkg.go.dev/goforj.dev/storage/driver/redisstorage"><img src="https://img.shields.io/badge/redis-CB3837?logo=redis&logoColor=white" alt="redis"></a> | Small blobs shared across processes | Whole value, transactional | Transactional for files. Directories use copy, then revision-checked delete. | Unsupported |
| <a href="https://pkg.go.dev/goforj.dev/storage/driver/ftpstorage"><img src="https://img.shields.io/badge/ftp-FF8C00?logo=filezilla&logoColor=white" alt="ftp"></a> | Existing FTP servers | Streamed, staged upload | Server rename | Unsupported |
| <a href="https://pkg.go.dev/goforj.dev/storage/driver/sftpstorage"><img src="https://img.shields.io/badge/sftp-1F6FEB?logo=gnu-bash&logoColor=white" alt="sftp"></a> | File transfers over SSH | Streamed, atomic replace | POSIX rename | Unsupported |
| <a href="https://pkg.go.dev/goforj.dev/storage/driver/s3storage"><img src="https://img.shields.io/badge/s3-569A31?logo=files&logoColor=white" alt="s3"></a> | Amazon S3 and compatible stores such as RustFS | Server-side, including multipart | Copy, recheck source, then conditional delete | Signed GET, 15 min |
| <a href="https://pkg.go.dev/goforj.dev/storage/driver/gcsstorage"><img src="https://img.shields.io/badge/gcs-4285F4?logo=googlecloud&logoColor=white" alt="gcs"></a> | Google Cloud Storage buckets | Server-side, preserves metadata | Copy, then generation-checked delete | Signed GET, 15 min on GCS |
| <a href="https://pkg.go.dev/goforj.dev/storage/driver/azureblobstorage"><img src="https://img.shields.io/badge/azureblob-0078D4?logo=files&logoColor=white" alt="azureblob"></a> | Azure Blob Storage containers | Streamed, preserves portable metadata | Copy, then ETag-checked delete | Read SAS, 15 min with account key |
| <a href="https://pkg.go.dev/goforj.dev/storage/driver/smbstorage"><img src="https://img.shields.io/badge/smb-2563EB?logo=files&logoColor=white" alt="smb"></a> | Direct connections to Windows and NAS file shares | Streamed, staged replacement | Server rename | Unsupported |
| <a href="https://pkg.go.dev/goforj.dev/storage/driver/dropboxstorage"><img src="https://img.shields.io/badge/dropbox-0061FF?logo=dropbox&logoColor=white" alt="dropbox"></a> | Dropbox files and folders | Buffered download and upload | Provider move | Temporary file link |
| <a href="https://pkg.go.dev/goforj.dev/storage/driver/googledrivestorage"><img src="https://img.shields.io/badge/googledrive-4285F4?logo=googledrive&logoColor=white" alt="googledrive"></a> | Google Drive folders and Shared Drives | Provider copy, unused destination | Rename or reparent by ID | Unsupported |
| <a href="https://pkg.go.dev/goforj.dev/storage/driver/onedrivestorage"><img src="https://img.shields.io/badge/onedrive-0078D4?logo=files&logoColor=white" alt="onedrive"></a> | OneDrive and SharePoint document libraries | Buffered download and upload | Rename or reparent by ID | Unsupported |
| <a href="https://pkg.go.dev/goforj.dev/storage/driver/webdavstorage"><img src="https://img.shields.io/badge/webdav-64748B?logo=files&logoColor=white" alt="webdav"></a> | WebDAV collections such as Nextcloud | Server COPY, unused destination | Server MOVE | Unsupported |
| <a href="https://pkg.go.dev/goforj.dev/storage/driver/rclonestorage"><img src="https://img.shields.io/badge/rclone-5A45FF?logo=rclone&logoColor=white" alt="rclone"></a> | Any configured Rclone remote, subject to its capabilities | Provider-native or streamed | Native rename for local files when available. Other moves verify the copy before deleting. | Remote-dependent |

If a backend would benefit from a first-class driver, [open an issue](https://github.com/goforj/storage/issues/new) and tell us what you need it to support. For other backends, see the [full list of Rclone backends](https://rclone.org/overview/). See the [inline Rclone example](examples/rclone_local/main.go) for a local write and read.

Use Rclone with trusted remotes and directory trees. Its local remote follows the filesystem's symlink behavior. Use the first-party local driver when operations must stay inside a filesystem root.

<a id="directories-and-access"></a>

**Directory operations**

- Dropbox, Google Drive, OneDrive, and WebDAV return `ErrUnsupported`.
- S3, GCS, and Azure Blob delete only empty directory markers.
- Other drivers delete empty directories. Rclone depends on the remote.

Azure Blob directory moves return `ErrConflict` before writing the destination if a blob shares a path with a virtual directory or a trailing-slash key is backed by an object other than an empty directory marker.

## Transfer files

Use `storage.GetWithLimit` when a request or job reads a file into memory. For example, cap a report at 8 MiB with `storage.GetWithLimit(ctx, disk, "reports/annual.csv", 8<<20)`. An oversized file returns `storage.ErrTooLarge`.

Use `storage.WriteStream` to write from an `io.Reader` to a local, S3, GCS, or Azure Blob disk. The caller closes the reader. The stream can have an unknown length. The write replaces the destination after the reader reaches EOF.

The [CSV import example](examples/import_csv/main.go) streams an HTTP response into S3. To run it, start the RustFS service from the [backup example](examples/backup/README.md). Run `go run ./import_csv <export-url>` from `examples` with a working HTTP export URL. The command writes the response to `exports/orders.csv`.

When the source is another disk, pass both disks to `storage.CopyFile`. For S3 disks on the same endpoint and region with matching credentials, a copy up to 5 GiB can stay on the provider. Other copies stream through the application and require a streaming reader and writer. The copy replaces an existing destination and keeps the source.

```go
err := storage.CopyFile(ctx, local, "exports/orders.csv", archive, "orders.csv")
```

S3 buffers small files in 64 KiB and uses 16 MiB parts for larger streams, up to 10,000 parts. GCS uses 4 MiB resumable chunks. Azure Blob uses 4 MiB blocks, up to 50,000 blocks. Use the sized object API on Azure Blob when you need larger blocks.

## Copy large S3 objects

Copies within an S3 disk use provider-side multipart copy for objects larger than 5 GiB. Each part uses a source byte range, so the file does not pass through your app. The copy carries source tags and file metadata. The provider publishes the destination after all parts succeed.

Allow the disk to read tags on the source and write them on the destination. For a versioned source, grant access to the source version and its tags. If a copy fails partway through, Storage attempts to abort the multipart upload.

## Move or delete a listed S3 entry

S3 can store a file named `reports` alongside the folder `reports/`. When an application acts on a row from a cursor page, pass the row's `storage.Entry` to `storage.MoveEntry` or `storage.DeleteEntry`. The entry's kind selects the file or folder at that path.

```go
err := storage.MoveEntry(ctx, disk, entry, "archive/reports")
```

Move a directory to an unused destination and keep exclusive access to that destination until the move completes. `DeleteEntry` deletes files and empty directory markers. A directory with children returns `storage.ErrForbidden`. An object with data at a trailing-slash key returns `storage.ErrUnsupported` during a directory move or deletion.

S3 directory markers require a backend that supports conditional writes and deletes. `MakeDir` returns `storage.ErrConflict` if the marker key already contains data. Deleting a marker whose ETag changed also returns `storage.ErrConflict`. On Amazon S3, grant `s3:GetObject`, `s3:PutObject`, and `s3:DeleteObject` for the marker keys used by these operations.

## Sign requests for clients

On S3, use `storage.SignDownload` or `storage.SignUpload` when a client needs temporary access to one object. Pass the TTL in whole seconds, from one second to seven days. Temporary credentials can expire sooner. Send the returned URL, method, and headers to the client.

```go
upload, err := storage.SignUpload(ctx, disk, "incoming/report.csv", 5*time.Minute)
```

The upload request can replace an existing object at that path. Choose the path and authorize the caller before signing. For browser uploads, configure the bucket's CORS policy to allow the app's origin, the returned method, and any signed headers.

## Testing with fakes

Pass `storagetest.Fake(t)` to the code under test. Use `AssertExists`, `AssertMissing`, or `AssertContents` to check what it wrote. The fake buffers streamed writes in memory and replaces a file once the input reaches EOF. Use `storagetest.FakeManager` when the code selects a disk by name.

```go
func TestWriteNote(t *testing.T) {
	disk := storagetest.Fake(t)
	if err := disk.Put(t.Context(), "notes/hello.txt", []byte("hello from storage")); err != nil {
		t.Fatal(err)
	}

	storagetest.AssertContents(t, disk, "notes/hello.txt", []byte("hello from storage"))
}
```

For a disk you already have, bind its name and the current test with [diskassert.New](storagetest/diskassert/example_test.go). The `goforj.dev/storage/storagetest/diskassert` package works without importing cloud clients. This example uses `goforj.dev/storage/driver/memorystorage`.

```go
func TestReceipt(t *testing.T) {
	disk, err := storage.Build(t.Context(), memorystorage.Config{})
	if err != nil {
		t.Fatal(err)
	}
	files := diskassert.New(t, "receipts", disk)
	files.RequireMissing("invoice.txt")

	want := []byte("Paid")
	if err := disk.Put(t.Context(), "invoice.txt", want); err != nil {
		t.Fatal(err)
	}
	files.RequireExists("invoice.txt").
		RequireContent("invoice.txt", want)

	files.AssertMissing("draft.txt")
}
```

`RequireExists`, `RequireMissing` and `RequireContent` stop the test on failure. Use `AssertExists`, `AssertMissing` and `AssertContent` to collect independent failures. A mismatch reports the disk name, the first differing byte offset and both lengths. Paths and file contents stay out of the report.

## Benchmarks

- **Streaming reads.** An 8 MiB read from RustFS allocated about **31 KiB** with the S3 streaming API and **20 MiB** with `Get`. [Benchmark results and reproduction steps](docs/bench/README.md)
- **Transfer integrity.** Each of eight fixtures uploaded and downloaded **100 GB**, with a SHA-256 check on every object. [Recorded transfer run](examples/transfer/README.md#recorded-run)

<!-- bench:embed:start -->

<details>
<summary>Copy results and benchmark charts</summary>

**8 MiB copy on local benchmark fixtures**

| Fixture | ms/op | KiB allocated/op | Allocations/op |
| --- | ---: | ---: | ---: |
| local | 8.851 | 35.9 | 89.1 |
| memory | 0.289 | 8192.6 | 11.0 |
| rclone_local | 11.668 | 75.5 | 146.4 |
| ftp | 2.770 | 100.1 | 422.1 |
| sftp | 85.930 | 19702.5 | 6542.2 |
| redis | 5.794 | 8211.6 | 241.0 |
| gcs | 12.036 | 16791.0 | 1208.4 |
| s3 | 32.221 | 78.6 | 934.4 |
| rclone_s3 | 67.041 | 126.9 | 1573.0 |

![Storage benchmark latency chart](docs/bench/benchmarks_ns.svg?t=dba88acd5e3c)

![Storage benchmark allocated bytes chart](docs/bench/benchmarks_bytes.svg?t=dba88acd5e3c)

![Storage benchmark allocation count chart](docs/bench/benchmarks_allocs.svg?t=dba88acd5e3c)

![Storage benchmark iteration chart](docs/bench/benchmarks_ops.svg?t=dba88acd5e3c)

</details>
<!-- bench:embed:end -->

## Upgrading to v0.13

Pass a context to constructors and operations. Replace `storage.BuildContext(ctx, cfg)` with `storage.Build(ctx, cfg)` and `disk.WithContext(ctx).Get(path)` with `disk.Get(ctx, path)`. Close standalone disks with `disk.Close()` and manager-owned disks with `manager.Close()`. See the [v0.13.0 upgrade notes](https://github.com/goforj/storage/releases/tag/v0.13.0) for custom drivers and streaming.

## Cursor pagination

Use `storage.ListCursorPage` on S3 or Google Cloud Storage (GCS) to list immediate children one backend page at a time. Start with an empty cursor. Pass `NextCursor` back with the same disk and path until it is empty.

```go
for cursor := ""; ; {
	page, err := storage.ListCursorPage(ctx, disk, "reports", cursor, 50)
	if err != nil {
		return err
	}
	for _, entry := range page.Entries {
		fmt.Println(entry.Path)
	}
	if page.NextCursor == "" {
		break
	}
	cursor = page.NextCursor
}
```

S3 and GCS accept limits from 1 to 1,000. The provider can return a short or empty page with a continuation token. Use the cursor to detect the last page. A file and directory with the same path can appear separately. Each page reflects the live listing.

## API reference

The snippets below return errors to the caller. See the [package documentation](https://pkg.go.dev/goforj.dev/storage) for the full API.

<!-- api:embed:start -->

## API Index

| Group | Functions |
|------:|-----------|
| **Files** | [FS](#fs) · [Delete](#storage-delete) · [Get](#storage-get) · [Move](#storage-move) · [Put](#storage-put) · [URL](#storage-url) |
| **Directories** | [CountFiles](#countfiles) · [ListPage](#listpage) · [PaginateEntries](#paginateentries) · [List](#storage-list) · [Walk](#storage-walk) |
| **Construction** | [Build](#build) |
| **Manager** | [New](#new) |
| **Streaming** | [GetWithLimit](#getwithlimit) · [Objects](#objects) |
| **Paths** | [JoinPrefix](#joinprefix) · [NormalizePath](#normalizepath) |
| **Driver Constructors** | [azureblob](#azureblobstorage-new) · [dropbox](#dropboxstorage-new) · [ftp](#ftpstorage-new) · [gcs](#gcsstorage-new) · [googledrive](#googledrivestorage-new) · [local](#localstorage-new) · [memory](#memorystorage-new) · [onedrive](#onedrivestorage-new) · [rclone](#rclonestorage-new) · [redis](#redisstorage-new) · [s3](#s3storage-new) · [s3storage.PrepareBucket](#s3storage-preparebucket) · [sftp](#sftpstorage-new) · [smb](#smbstorage-new) · [webdav](#webdavstorage-new) |
| **Rclone Config** | [RenderLocal](#rclonestorage-renderlocal) · [RenderS3](#rclonestorage-renders3) |


<a id="core"></a>

## Files

### <a id="fs"></a>FS

FS presents a disk as a read-only Go filesystem rooted at ".". The caller
owns the disk and must keep ctx alive while using the filesystem. Open
streams files when supported and otherwise reads the entire file with Get.
Permissions are synthetic and modification times are unknown.

```go
ctx := context.Background()
disk, err := storage.Build(ctx, memorystorage.Config{})
if err != nil { return err }
defer disk.Close()
if err := disk.Put(ctx, "reports/june.csv", []byte("sales,42")); err != nil { return err }
files := storage.FS(ctx, disk)
matches, err := fs.Glob(files, "reports/*.csv")
if err != nil { return err }
fmt.Println(matches)
// [reports/june.csv]
data, err := fs.ReadFile(files, "reports/june.csv")
if err != nil { return err }
fmt.Println(string(data))
// sales,42
```

### <a id="storage-delete"></a>Storage.Delete

Delete removes the object at path.

```go
disk, err := storage.Build(context.Background(), memorystorage.Config{})
if err != nil {
	return err
}
const path = "docs/readme.txt"
if err := disk.Put(context.Background(), path, []byte("hello")); err != nil {
	return fmt.Errorf("write file: %w", err)
}
if err := disk.Delete(context.Background(), path); err != nil {
	return fmt.Errorf("delete file: %w", err)
}

exists, err := disk.Exists(context.Background(), path)
if err != nil {
	return fmt.Errorf("check whether file exists: %w", err)
}
fmt.Println(exists)
// false
```

### <a id="storage-get"></a>Storage.Get

Get reads the object at path.

```go
disk, err := storage.Build(context.Background(), memorystorage.Config{})
if err != nil {
	return err
}
defer disk.Close()

ctx, cancel := context.WithCancel(context.Background())
cancel()

_, err = disk.Get(ctx, "docs/readme.txt")
fmt.Println(errors.Is(err, context.Canceled))
// true
```

### <a id="storage-move"></a>Storage.Move

Move moves the object or directory tree at src to dst.

For directory moves implemented as copy and delete, reserve the destination
for the move. If copying fails, the driver rolls back entries it copied. If source deletion fails, the complete destination and some source entries can both remain.

S3 rechecks the copied source before requesting an ETag-conditional delete. Pause source metadata and tag edits during the move. On general-purpose buckets, metadata can change without changing the ETag used by the delete.

Rclone uses a native rename for local files when available. If the rename is unavailable, the destination must be unused. For Rclone moves that copy and delete, reserve the destination and pause source writes until the move returns. Rclone verifies the copy before deleting the source. When verification detects a change, the move returns ErrConflict and keeps the source.

```go
disk, err := storage.Build(context.Background(), memorystorage.Config{})
if err != nil {
	return err
}
if err := disk.Put(context.Background(), "docs/readme.txt", []byte("hello")); err != nil {
	return err
}

if err := disk.Move(context.Background(), "docs/readme.txt", "archive/readme.txt"); err != nil {
	return err
}
data, err := disk.Get(context.Background(), "archive/readme.txt")
if err != nil {
	return err
}
fmt.Println(string(data))
// hello
```

### <a id="storage-put"></a>Storage.Put

Put writes an object at path, overwriting any existing object.

```go
disk, err := storage.Build(context.Background(), memorystorage.Config{})
if err != nil {
	return err
}
if err := disk.Put(context.Background(), "docs/readme.txt", []byte("hello")); err != nil {
	return err
}

entry, err := disk.Stat(context.Background(), "docs/readme.txt")
if err != nil {
	return err
}
fmt.Println(entry.Path, entry.Size)
// docs/readme.txt 5
```

### <a id="storage-url"></a>Storage.URL

URL returns a usable access URL when the driver supports it.

```go
disk, err := storage.Build(context.Background(), memorystorage.Config{})
if err != nil {
	return err
}

if err := disk.Put(context.Background(), "docs/readme.txt", []byte("hello")); err != nil {
	return err
}

_, err = disk.URL(context.Background(), "docs/readme.txt")
fmt.Println("URL unsupported:", errors.Is(err, storage.ErrUnsupported))
// URL unsupported: true
```

## Directories

### <a id="countfiles"></a>CountFiles

CountFiles returns the recursive count of non-directory entries under path.

CountFiles uses Walk under the hood, so it works across drivers that support
recursive traversal.

```go
ctx := context.Background()
disk, err := storage.Build(ctx, memorystorage.Config{})
if err != nil {
	return err
}
defer disk.Close()

if err := disk.Put(ctx, "docs/readme.txt", []byte("hello")); err != nil {
	return err
}
if err := disk.Put(ctx, "docs/archive/guide.txt", []byte("guide")); err != nil {
	return err
}

total, err := storage.CountFiles(ctx, disk, "docs")
if err != nil {
	return err
}
fmt.Println(total)
// 2
```

### <a id="listpage"></a>ListPage

ListPage returns one offset-based page of immediate children under path.
It uses the driver's paging method when available and otherwise pages the result of List.
The limit bounds the returned entries. A driver may still fetch the full listing.
Use [cursor pagination](#cursor-pagination) to fetch one provider page on S3 or GCS.

```go
disk, err := storage.Build(context.Background(), memorystorage.Config{})
if err != nil {
	return err
}
if err := disk.Put(context.Background(), "docs/a.txt", []byte("a")); err != nil {
	return err
}
if err := disk.Put(context.Background(), "docs/b.txt", []byte("b")); err != nil {
	return err
}

for offset := 0; ; {
	page, err := storage.ListPage(context.Background(), disk, "docs", offset, 1)
	if err != nil {
		return err
	}
	for _, entry := range page.Entries {
		fmt.Println(entry.Path)
		// docs/a.txt
		// docs/b.txt
	}

	// A full page can also be the last page.
	if !page.HasMore {
		break
	}
	offset += len(page.Entries)
}
```

### <a id="paginateentries"></a>PaginateEntries

PaginateEntries returns a clamped page without mutating the caller's entry slice.

```go
entries := []storage.Entry{{Path: "a.txt"}, {Path: "b.txt"}, {Path: "c.txt"}}
page := storage.PaginateEntries(entries, 1, 1)
fmt.Println(page.Entries[0].Path, page.HasMore)
// b.txt true
```

### <a id="storage-list"></a>Storage.List

List returns immediate children sorted by path. Pass an empty path to list the disk root.

Each entry path is relative to the disk root. Use Walk to visit descendants.

```go
disk, err := storage.Build(context.Background(), memorystorage.Config{})
if err != nil {
	return err
}
if err := disk.Put(context.Background(), "docs/readme.txt", []byte("hello")); err != nil {
	return err
}

entries, err := disk.List(context.Background(), "docs")
if err != nil {
	return err
}
for _, entry := range entries {
	fmt.Println(entry.Path)
	// docs/readme.txt
}
```

### <a id="storage-walk"></a>Storage.Walk

Walk visits entries recursively in deterministic path order.

```go
disk, err := storage.Build(context.Background(), memorystorage.Config{})
if err != nil {
	return err
}
if err := disk.Put(context.Background(), "docs/archive/guide.txt", []byte("hello")); err != nil {
	return err
}

if err := disk.Walk(context.Background(), "docs", func(entry storage.Entry) error {
	fmt.Println(entry.Path)
	// docs/archive
	// docs/archive/guide.txt
	return nil
}); err != nil {
	return err
}
```

## Construction

### <a id="build"></a>Build

Build opens a standalone disk using ctx for setup.

```go
ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
defer cancel()
disk, err := storage.Build(ctx, memorystorage.Config{})
if err != nil {
	return err
}
defer disk.Close()

if err := disk.Put(ctx, "notes/hello.txt", []byte("hello")); err != nil {
	return err
}
```

## Manager

### <a id="new"></a>New

New opens the configured disks. Set `Default` to one of their names and call `manager.Close()` at shutdown to close them all.

```go
manager, err := storage.New(context.Background(), storage.Config{
	Default: "scratch",
	Disks: map[storage.DiskName]storage.DriverConfig{
		"scratch": memorystorage.Config{},
		"uploads": memorystorage.Config{},
	},
})
if err != nil {
	return err
}

uploads, err := manager.Disk("uploads")
if err != nil {
	return err
}

if err := uploads.Put(context.Background(), "notes/hello.txt", []byte("hello")); err != nil {
	return err
}

// Check the same path on the default disk to verify that the disks are independent.
exists, err := manager.Default().Exists(context.Background(), "notes/hello.txt")
if err != nil {
	return err
}
fmt.Println("On the default disk:", exists)
// On the default disk: false

if err := manager.Close(); err != nil {
	return err
}
```

## Streaming

### <a id="getwithlimit"></a>GetWithLimit

GetWithLimit reads a file into memory with a caller-supplied byte limit. It returns `ErrTooLarge` and no data if the file exceeds the limit. A zero limit accepts only an empty file. All first-class drivers support bounded reads. A custom driver must support streamed or bounded reads.

Use a limit your application can afford to hold in memory. Use `storage.ReadStream` to process larger files on drivers that expose a stream.

See the [local streaming example](examples/local_stream/main.go) for a write and read.

### <a id="objects"></a>Objects

Objects returns a driver's streaming object capability. Each streaming call
takes its own context. Unsupported drivers return ErrUnsupported.

Download with OpenObject and close the returned reader. Upload with
PutObject and pass the reader's exact byte count. WalkObjects
visits objects one provider page at a time. For a direct driver handle, call
storagecore.Objects.

Use the [backup example](examples/backup/README.md) to start RustFS before running this upload.

```go
// Run the RustFS backup demo first to create the bucket.
ctx := context.Background()
disk, err := storage.Build(ctx, s3storage.Config{
	Bucket:          "storage-demo",
	Region:          "us-east-1",
	Endpoint:        "http://127.0.0.1:19000",
	UsePathStyle:    true,
	AccessKeyID:     "storage-demo",
	SecretAccessKey: "storage-demo-password",
})
if err != nil {
	return fmt.Errorf("build S3 disk: %w", err)
}

objects, err := storage.Objects(disk)
if err != nil {
	return fmt.Errorf("open object streaming API: %w", err)
}

// A sized upload requires the exact byte count before the reader is consumed.
body := strings.NewReader("hello from storage")
info, err := objects.PutObject(ctx, "stream.txt", body, storagecore.PutObjectOptions{
	Size: body.Size(),
})
if err != nil {
	return fmt.Errorf("upload object: %w", err)
}
fmt.Println(info.Key, info.Size)
// stream.txt 18
```

## Paths

### <a id="joinprefix"></a>JoinPrefix

JoinPrefix combines a disk prefix with a path using slash separators.

```go
fmt.Println(storage.JoinPrefix("assets", "logo.svg"))
// assets/logo.svg
```

### <a id="normalizepath"></a>NormalizePath

NormalizePath cleans a user path, normalizes separators, and rejects attempts
to escape the disk root or prefix root.

The empty string and root-like inputs normalize to the logical root.

```go
path, err := storage.NormalizePath(" /avatars//user-1.png ")
if err != nil {
	return err
}
fmt.Println(path)
// avatars/user-1.png
```

## Driver Constructors

### <a id="azureblobstorage-new"></a>azureblobstorage.New

New prepares a client without contacting Azure or creating a container.

The container must already exist. Use `AccountURL` for Azure Identity or `ConnectionString` for Azurite or account-key authentication. Signed read URLs require an account key.

```go
disk, err := azureblobstorage.New(context.Background(), azureblobstorage.Config{
	Container:       "backups",
	ConnectionString: os.Getenv("AZURE_STORAGE_CONNECTION_STRING"),
})
if err != nil {
	return err
}
defer disk.Close()
```

### <a id="dropboxstorage-new"></a>dropboxstorage.New

New prepares a Dropbox disk using an access token.

```go
disk, err := dropboxstorage.New(context.Background(), dropboxstorage.Config{
	Token: os.Getenv("DROPBOX_ACCESS_TOKEN"),
})
if err != nil {
	return err
}
defer disk.Close()
```

### <a id="ftpstorage-new"></a>ftpstorage.New

New connects to an existing FTP server using the supplied credentials.

Enable `StagedWrites` to publish uploads by rename. This requires server support and rename permission. Interrupted direct uploads can leave a partial file.

```go
disk, err := ftpstorage.New(context.Background(), ftpstorage.Config{
	Host:     "files.example.com",
	User:     "backups",
	Password: os.Getenv("FTP_PASSWORD"),
})
if err != nil {
	return err
}
defer disk.Close()
```

### <a id="gcsstorage-new"></a>gcsstorage.New

New opens a GCS disk for an existing bucket. This example uses Google Application Default Credentials.

```go
disk, err := gcsstorage.New(context.Background(), gcsstorage.Config{
	Bucket: "uploads",
})
if err != nil {
	return err
}
defer disk.Close()
```

### <a id="googledrivestorage-new"></a>googledrivestorage.New

New prepares a Google Drive disk that calls your token source for each request.

Set `SharedDriveID` for a Shared Drive. Reuse one disk handle to coordinate writes to the same path, or coordinate writers across separate handles in your application.

```go
disk, err := googledrivestorage.New(context.Background(), googledrivestorage.Config{
	FolderID: "backup-folder-id",
	TokenSource: func(context.Context) (string, error) {
		return os.Getenv("GOOGLE_DRIVE_ACCESS_TOKEN"), nil
	},
})
if err != nil {
	return err
}
defer disk.Close()
```

### <a id="localstorage-new"></a>localstorage.New

New constructs local storage rooted at cfg.Root with an optional prefix.

Use `BufferedWrites` for data you can recreate. The default syncs file contents before replacement. In either mode, a power loss can lose the directory update because the parent directory is unsynced.

```go
disk, err := localstorage.New(context.Background(), localstorage.Config{
	Root:   "./data",
	Prefix: "sandbox",
})
if err != nil {
	return err
}
defer disk.Close()
```

### <a id="memorystorage-new"></a>memorystorage.New

New constructs in-memory storage.

```go
disk, err := memorystorage.New(context.Background(), memorystorage.Config{})
if err != nil {
	return err
}
defer disk.Close()
```

### <a id="onedrivestorage-new"></a>onedrivestorage.New

New prepares a disk using a caller-managed Graph credential.

Use the document library's drive ID for SharePoint. An empty `DriveID` selects the signed-in user's OneDrive. Uploads and copies are limited to 250 MB.

```go
disk, err := onedrivestorage.New(context.Background(), onedrivestorage.Config{
	DriveID: "document-library-id",
	TokenSource: func(context.Context) (string, error) {
		return os.Getenv("ONEDRIVE_ACCESS_TOKEN"), nil
	},
})
if err != nil {
	return err
}
defer disk.Close()
```

### <a id="rclonestorage-new"></a>rclonestorage.New

New opens an Rclone remote. All disks in a process share one Rclone configuration. Define the backups remote before opening this disk.

```go
disk, err := rclonestorage.New(context.Background(), rclonestorage.Config{
	Remote: "backups:archive",
})
if err != nil {
	return err
}
defer disk.Close()
```

### <a id="redisstorage-new"></a>redisstorage.New

New constructs Redis-backed storage using Redigo.

When upgrading from v0.4.6 or earlier, stop all clients sharing a database and prefix, upgrade them together, then restart them. Older clients cannot read the new index.

```go
disk, err := redisstorage.New(context.Background(), redisstorage.Config{
	Addr:   "127.0.0.1:6379",
	Prefix: "scratch",
})
if err != nil {
	return err
}
defer disk.Close()
```

### <a id="s3storage-new"></a>s3storage.New

New prepares an S3 disk for an existing bucket. This example uses the default AWS credential chain.

```go
disk, err := s3storage.New(context.Background(), s3storage.Config{
	Bucket: "uploads",
	Region: "us-east-1",
})
if err != nil {
	return err
}
defer disk.Close()
```

### <a id="s3storage-preparebucket"></a>s3storage.PrepareBucket

PrepareBucket creates a missing bucket using the same configuration and credentials as the driver.
Existing buckets are unchanged. Permission failures never trigger a creation attempt.

```go
// Start the backup demo's RustFS container before running this example.
ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
defer cancel()

cfg := s3storage.Config{
	Bucket:          "storage-demo",
	Region:          "us-east-1",
	Endpoint:        "http://127.0.0.1:19000",
	UsePathStyle:    true,
	AccessKeyID:     "storage-demo",
	SecretAccessKey: "storage-demo-password",
}
if err := s3storage.PrepareBucket(ctx, cfg); err != nil {
	return fmt.Errorf("prepare S3 bucket: %w", err)
}
fmt.Println("bucket ready")
// bucket ready
```

### <a id="sftpstorage-new"></a>sftpstorage.New

New connects to an SFTP server and verifies its host key. Set SFTP_KEY_PATH to your private key file and SFTP_KNOWN_HOSTS to a known_hosts file that contains the server's key.

After canceling a write, let cleanup finish before closing the disk. A `.storage-tmp-` file may remain if cleanup cannot reach the server.

```go
disk, err := sftpstorage.New(context.Background(), sftpstorage.Config{
	Host:           "files.example.com",
	User:           "backups",
	KeyPath:        os.Getenv("SFTP_KEY_PATH"),
	KnownHostsPath: os.Getenv("SFTP_KNOWN_HOSTS"),
})
if err != nil {
	return err
}
defer disk.Close()
```

### <a id="smbstorage-new"></a>smbstorage.New

New opens a signed SMB session. Close the returned disk when it is no longer needed.

The server must support signing over SMB 2 or 3. Grant the account access on both the share and the filesystem.

```go
disk, err := smbstorage.New(context.Background(), smbstorage.Config{
	Address:  "fileserver.example.com",
	Share:    "backups",
	User:     "storage",
	Password: os.Getenv("SMB_PASSWORD"),
})
if err != nil {
	return err
}
defer disk.Close()
```

### <a id="webdavstorage-new"></a>webdavstorage.New

New prepares a WebDAV disk at an existing collection URL.

Copy and move require an unused destination. File deletion requires a strong ETag and support for `If-Match`.

```go
disk, err := webdavstorage.New(context.Background(), webdavstorage.Config{
	Endpoint: "https://files.example.com/remote.php/dav/files/backups/",
	User:     "backups",
	Password: os.Getenv("WEBDAV_PASSWORD"),
})
if err != nil {
	return err
}
defer disk.Close()
```

## Rclone Config

### <a id="rclonestorage-renderlocal"></a>rclonestorage.RenderLocal

RenderLocal returns ini-formatted rclone config for a local backend.

```go
cfg, err := rclonestorage.RenderLocal(rclonestorage.LocalRemote{Name: "local"})
if err != nil {
	return err
}
fmt.Print(cfg)
// [local]
// type = local
```

### <a id="rclonestorage-renders3"></a>rclonestorage.RenderS3

RenderS3 returns ini-formatted rclone config content for a single S3 remote.

```go
cfg, err := rclonestorage.RenderS3(rclonestorage.S3Remote{
	Name:            "assets",
	Region:          "us-east-1",
	AccessKeyID:     "example-key",
	SecretAccessKey: "example-secret",
})
if err != nil {
	return err
}

// Show the remote name without logging credentials.
header, _, _ := strings.Cut(cfg, "\n")
fmt.Println(header)
// [assets]
```
<!-- api:embed:end -->

## Development

```sh
make test                         # Test the root module
make test-examples                # Test the examples module
make test-integration             # Test all driver fixtures with Docker
make test-integration gcs         # Test GCS with its emulator
make test-coverage                # Generate combined coverage
go run ./docs/examplegen/main.go  # Regenerate the runnable examples
go run ./docs/readme/main.go      # Regenerate the API reference
make docs-watch                   # Regenerate docs and examples as code changes
```

Run `go test ./...` in each driver module you change. See `make help` for all
targets, the [test plan](TEST_PLAN.md) for fixture details, and the
[release runbook](scripts/RELEASE.md) for publishing.
