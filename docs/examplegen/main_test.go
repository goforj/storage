//go:build ignore

package main

import (
	"strings"
	"testing"
)

// TestReturnsError keeps the command wrapper out of examples with only callback returns.
func TestReturnsError(t *testing.T) {
	for _, tt := range []struct {
		code string
		want bool
	}{
		{"fmt.Println(42)", false},
		{"if err != nil { return }", false},
		{"if err != nil { return err }", true},
		{"if !ok { return fmt.Errorf(\"unexpected result\") }", true},
		{"walk(func() error { return err })", false},
		{"if err := walk(func() error { return nil }); err != nil { return err }", true},
		{"if {", false},
	} {
		if got := returnsError(tt.code); got != tt.want {
			t.Errorf("returnsError(%q) = %v, want %v", tt.code, got, tt.want)
		}
	}
}

// TestValidateExample distinguishes executable calls from comments, strings, and callbacks.
func TestValidateExample(t *testing.T) {
	for _, tt := range []struct {
		code string
		want string
	}{
		{"if {", "invalid example"},
		{"if err != nil { panic(err) }", "calling panic"},
		{"log.Fatal(err)", "calling log.Fatal"},
		{"defer func() { log.Fatalf(\"%v\", err) }()", "calling log.Fatalf"},
		{"fmt.Println(1)", "expected output"},
		{"fmt.Println(1)\n//", "expected output"},
		{"fmt.Println(1)\n// 1\nfmt.Print(2)", "example.go:13: show the expected output"},
		{"fmt.Printf(\"%d\",\n1)\n// 1", ""},
		{"fmt.Println(1) // 1", ""},
		{"// panic(err)\nfmt.Println(\"log.Fatal(err)\")\n// log.Fatal(err)", ""},
		{"fmt.Fprintln(os.Stderr, err)", ""},
	} {
		err := validateExample(Example{File: "example.go", Line: 10, Code: tt.code})
		if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
			t.Errorf("validateExample(%q) = %v, want %q", tt.code, err, tt.want)
		}
	}
}
