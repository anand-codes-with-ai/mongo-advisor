package main

import (
	"io"
	"runtime/debug"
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

func TestBuildVersion(t *testing.T) {
	vcs := []debug.BuildSetting{{Key: "vcs.revision", Value: "abc123"}, {Key: "vcs.time", Value: "2026-12-01T00:00:00Z"}}
	tests := []struct {
		name    string
		v, c, d string
		bi      *debug.BuildInfo
		want    string
	}{
		{"ldflags win", "0.1.0", "f00", "2026-01-01", &debug.BuildInfo{Main: debug.Module{Version: "v9.9.9"}, Settings: vcs}, "0.1.0 f00 2026-01-01"},
		{"go install", "dev", "none", "unknown", &debug.BuildInfo{Main: debug.Module{Version: "v0.1.1"}}, "0.1.1 none unknown"},
		{"go build in checkout", "dev", "none", "unknown", &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}, Settings: vcs}, "dev abc123 2026-12-01T00:00:00Z"},
		{"no build info", "dev", "none", "unknown", nil, "dev none unknown"},
	}
	for _, tt := range tests {
		v, c, d := buildVersion(tt.v, tt.c, tt.d, tt.bi)
		if got := v + " " + c + " " + d; got != tt.want {
			t.Errorf("%s: got %q, want %q", tt.name, got, tt.want)
		}
	}
}
