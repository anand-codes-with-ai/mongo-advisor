package main

import (
	"encoding/json"
	"io"
	"runtime/debug"
	"strings"
	"testing"
)

func TestRunExitCodes(t *testing.T) {
	t.Setenv("MONGODB_URI", "")
	log := "../../testdata/logv2/mongod-8.2.log"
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
		{[]string{"scan", "--log", log, "--format", "script"}, 0},
		{[]string{"scan", "--log", "../../testdata/logv2"}, 0},         // directory
		{[]string{"scan", "--log", "../../testdata/logv2/*.log"}, 0},   // glob
		{[]string{"scan", "--log", "../../testdata/nothing-*.log"}, 2}, // glob without match
		{[]string{"scan", "--log", "-", "--log", "-"}, 2},
		{[]string{"scan", "--log", log, "--since", "yesterday"}, 2},
		{[]string{"scan", "--log", log, "--since", "2026-12-02T00:00:00Z", "--until", "2026-12-01T00:00:00Z"}, 2},
		{[]string{"scan", "--log", log, "--fail-on", "1"}, 3},
		{[]string{"scan", "--log", log, "--fail-on", "100000000"}, 0},
		{[]string{"scan", "--log", log, "--fail-on", "-1"}, 2},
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

func TestRedact(t *testing.T) {
	uri := "mongodb://advisor:s3cr%40t@db1:27017,db2:27017/?replicaSet=rs0"
	msg := "error parsing uri mongodb://advisor:s3cr%40t@db1:27017: s3cr@t"
	if got := redact(msg, uri); strings.Contains(got, "s3cr") {
		t.Errorf("password left in %q", got)
	}
	if got := redact("plain", "mongodb://db1"); got != "plain" {
		t.Errorf("no userinfo: %q", got)
	}
}

func TestSinceUntil(t *testing.T) {
	// The 8.2 fixture spans 2026-11-29 (workload) to 2026-12-06 (later captures).
	type input struct {
		Operations int            `json:"operations"`
		Skipped    map[string]int `json:"skipped"`
	}
	scanJSON := func(extra ...string) input {
		var out strings.Builder
		args := append([]string{"scan", "--log", "../../testdata/logv2/mongod-8.2.log", "--format", "json"}, extra...)
		if code := run(args, &out, io.Discard); code != 0 {
			t.Fatalf("%q: exit %d", args, code)
		}
		var r struct{ Input input }
		if err := json.Unmarshal([]byte(out.String()), &r); err != nil {
			t.Fatal(err)
		}
		return r.Input
	}
	all := scanJSON()
	early := scanJSON("--until", "2026-12-01T00:00:00Z")
	late := scanJSON("--since", "2026-12-01T00:00:00Z")
	outside := "outside --since/--until"
	if early.Skipped[outside] == 0 || early.Operations+early.Skipped[outside] != all.Operations ||
		early.Operations != late.Skipped[outside] || late.Operations != early.Skipped[outside] {
		t.Errorf("all %+v\nearly %+v\nlate %+v", all, early, late)
	}
}
