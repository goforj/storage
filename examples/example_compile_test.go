package examples

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestExamplesBuild verifies every documented example remains directly buildable.
func TestExamplesBuild(t *testing.T) {
	t.Parallel()

	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("cannot read examples directory: %v", err)
	}

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		path := filepath.Join(".", name)

		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if err := buildExample(path); err != nil {
				t.Fatalf("example %q failed to build:\n%s", name, err)
			}
		})
	}
}

// buildExample compiles one example in module isolation and returns its diagnostic output.
func buildExample(exampleDir string) error {
	cmd := exec.Command(
		"go", "build",
		"-o", os.DevNull,
		".",
	)
	cmd.Dir = exampleDir
	cmd.Env = append(os.Environ(), "GOWORK=off")

	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return errors.New(stderr.String())
	}

	return nil
}

// TestExampleOutput checks what self-contained documentation workflows show the reader.
func TestExampleOutput(t *testing.T) {
	t.Parallel()

	for _, example := range []struct {
		name string
		want string
	}{
		{"new", "On the default disk: false\n"},
		{"local_stream", "hello from storage\n"},
		{"pagedstorage_listpage", "docs/a.txt\ndocs/b.txt\n"},
		{"storage_move", "hello\n"},
		{"storage_put", "docs/readme.txt 5\n"},
		{"storage_url", "URL unsupported: true\n"},
		{"storage_walk", "docs/archive\ndocs/archive/guide.txt\n"},
		{"storage_get", "true\n"},
	} {
		t.Run(example.name, func(t *testing.T) {
			cmd := exec.Command("go", "run", ".")
			cmd.Dir = example.name
			cmd.Env = append(os.Environ(), "GOWORK=off")

			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("run example: %v\n%s", err, output)
			}
			if string(output) != example.want {
				t.Fatalf("output = %q, want %q", output, example.want)
			}
		})
	}
}
