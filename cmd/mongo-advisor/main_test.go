package main

import (
	"io"
	"testing"
)

func TestRunExitCodes(t *testing.T) {
	tests := []struct {
		args []string
		want int
	}{
		{nil, 2},
		{[]string{"version"}, 0},
		{[]string{"bogus"}, 2},
		{[]string{"scan"}, 2},
		{[]string{"scan", "--uri", "mongodb://x", "--log", "f"}, 2},
		{[]string{"scan", "--log", "f", "--format", "xml"}, 2},
		{[]string{"scan", "--log", "f", "extra"}, 2},
		{[]string{"scan", "--log", "f"}, 1}, // valid flags, not implemented yet
	}
	for _, tt := range tests {
		if got := run(tt.args, io.Discard, io.Discard); got != tt.want {
			t.Errorf("run(%q) = %d, want %d", tt.args, got, tt.want)
		}
	}
}
