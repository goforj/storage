//go:build ignore

package main

import "testing"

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
