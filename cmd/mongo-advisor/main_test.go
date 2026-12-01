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
		{[]string{"scan", "--uri", "mongodb://x", "--log", "/nonexistent"}, 1}, // valid: uri lists indexes
		{[]string{"scan", "--log", "f", "--db", "x"}, 2},
		{[]string{"scan", "--uri", "mongodb://x", "--log", "f", "--db", "x"}, 2},
		{[]string{"scan", "--log", "f", "--min-waste", "-1"}, 2},
		{[]string{"scan", "--log", "f", "--format", "xml"}, 2},
		{[]string{"scan", "--log", "f", "extra"}, 2},
		{[]string{"scan", "--log", "/nonexistent"}, 1},
		{[]string{"scan", "--log", "../../testdata/logv2/mongod-8.2.log"}, 0},
		{[]string{"scan", "--log", "../../testdata/logv2/mongod-8.2.log", "--format", "json"}, 0},
	}
	for _, tt := range tests {
		if got := run(tt.args, io.Discard, io.Discard); got != tt.want {
			t.Errorf("run(%q) = %d, want %d", tt.args, got, tt.want)
		}
	}
}
