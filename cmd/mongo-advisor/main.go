// Command mongo-advisor recommends indexes to create and drop for a
// self-hosted MongoDB workload.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"github.com/anand-codes-with-ai/mongo-advisor/internal/analyze"
	"github.com/anand-codes-with-ai/mongo-advisor/internal/ingest"
	"github.com/anand-codes-with-ai/mongo-advisor/internal/report"
	"github.com/anand-codes-with-ai/mongo-advisor/internal/shape"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// Set at release time by GoReleaser via -ldflags "-X main.version=...".
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

// buildVersion fills what the ldflags left unset from the build info Go
// embeds in every binary: the module version for `go install ...@vX.Y.Z`,
// and the VCS revision and time for a `go build` in a git checkout.
func buildVersion(v, c, d string, bi *debug.BuildInfo) (string, string, string) {
	if bi == nil {
		return v, c, d
	}
	if mv := bi.Main.Version; v == "dev" && mv != "" && mv != "(devel)" {
		v = strings.TrimPrefix(mv, "v") // GoReleaser versions have no "v"
	}
	for _, s := range bi.Settings {
		switch {
		case s.Key == "vcs.revision" && c == "none":
			c = s.Value
		case s.Key == "vcs.time" && d == "unknown":
			d = s.Value
		}
	}
	return v, c, d
}

const usage = `Usage:
  mongo-advisor doctor [--uri URI] [--db NAME]... [--member HOST=ADDR]...
  mongo-advisor scan --uri URI [--db NAME]... [flags]
  mongo-advisor scan --log FILE [--log FILE]... [--uri URI] [flags]

Logs: a file, directory, glob or - (stdin); gzip ok. The URI may come from
$MONGODB_URI. Flags: --since, --until, --min-waste N, --fail-on N,
--format markdown|json|script, --out FILE. See scan -h.
  mongo-advisor version
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run returns the process exit code: 0 ok, 1 runtime error (or doctor found a
// problem), 2 usage error, 3 a recommendation reached --fail-on.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "version":
		bi, _ := debug.ReadBuildInfo()
		v, c, d := buildVersion(version, commit, date, bi)
		fmt.Fprintf(stdout, "mongo-advisor %s (commit %s, built %s)\n", v, c, d)
		return 0
	case "scan":
		return scan(args[1:], stdout, stderr)
	case "doctor":
		return doctor(args[1:], stdout, stderr)
	case "-h", "--help", "help":
		fmt.Fprint(stdout, usage)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown command %q\n%s", args[0], usage)
		return 2
	}
}

// list is a repeatable string flag.
type list []string

func (l *list) String() string     { return strings.Join(*l, ",") }
func (l *list) Set(v string) error { *l = append(*l, v); return nil }

func scan(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("scan", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var logs, dbs list
	uri := fs.String("uri", "", "MongoDB connection URI: reads system.profile, or with --log only lists indexes (default: $MONGODB_URI)")
	fs.Var(&logs, "log", "mongod logv2 file, directory, glob or - for stdin; gzip ok (repeatable)")
	fs.Var(&dbs, "db", "database whose system.profile to read (repeatable; default: all with profiling on)")
	remap := hostMap{}
	fs.Var(remap, "member", "HOST=ADDR: dial replica set member HOST (as the set names it) at ADDR (repeatable)")
	since := fs.String("since", "", "only operations at or after this time: RFC 3339 (2026-12-01T09:00:00Z) or a duration ago (24h)")
	until := fs.String("until", "", "only operations before this time: RFC 3339 or a duration ago")
	minWaste := fs.Int64("min-waste", analyze.DefaultOptions.MinWaste, "recommend for shapes averaging at least this many wasted reads per execution")
	minWindow := fs.Duration("min-window", analyze.DefaultOptions.MinWindow, "with --uri: index usage observed for less than this on any member is 'not enough data', not unused")
	maxShapes := fs.Int("max-shapes", 50000, "analyze at most this many distinct query shapes; operations of further new shapes are counted, not analyzed (0: no cap)")
	failOn := fs.Int64("fail-on", 0, "exit 3 if a recommendation has at least this impact (0: never), e.g. to fail a CI job")
	format := fs.String("format", "markdown", "output format: markdown, json, or script (mongosh commands only)")
	out := fs.String("out", "", "write report to FILE instead of stdout")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *uri == "" {
		*uri = os.Getenv("MONGODB_URI") // keeps the password out of shell history and ps
	}
	src := source{uri: *uri, dbs: dbs, maxShapes: *maxShapes, remap: remap}
	var err error
	now := time.Now()
	if src.since, err = parseWhen(*since, now); err != nil {
		fmt.Fprintln(stderr, "--since:", err)
		return 2
	}
	if src.until, err = parseWhen(*until, now); err != nil {
		fmt.Fprintln(stderr, "--until:", err)
		return 2
	}
	render := map[string]func(io.Writer, report.Input) error{
		"markdown": report.Markdown, "json": report.JSON, "script": report.Script}[*format]
	switch {
	case fs.NArg() > 0:
		fmt.Fprintf(stderr, "unexpected arguments: %v\n", fs.Args())
		return 2
	case *uri == "" && len(logs) == 0:
		fmt.Fprintln(stderr, "--uri (or $MONGODB_URI) or --log is required")
		return 2
	case len(dbs) > 0 && (*uri == "" || len(logs) > 0):
		fmt.Fprintln(stderr, "--db only applies when reading system.profile (--uri without --log)")
		return 2
	case *minWaste < 0 || *minWindow < 0 || *maxShapes < 0 || *failOn < 0:
		fmt.Fprintln(stderr, "--min-waste, --min-window, --max-shapes and --fail-on must be >= 0")
		return 2
	case render == nil:
		fmt.Fprintf(stderr, "invalid --format %q: want markdown, json or script\n", *format)
		return 2
	case !src.since.IsZero() && !src.until.IsZero() && !src.since.Before(src.until):
		fmt.Fprintln(stderr, "--since must be before --until")
		return 2
	}
	if src.logs, err = expandLogs(logs); err != nil {
		fmt.Fprintln(stderr, "scan:", err)
		return 2
	}

	in, err := collect(src, analyze.Options{MinWaste: *minWaste, MinWindow: *minWindow})
	if err != nil {
		fmt.Fprintln(stderr, "scan:", redact(err.Error(), *uri)+connectHint(err))
		return 1
	}
	var buf bytes.Buffer
	if err := render(&buf, in); err != nil {
		fmt.Fprintln(stderr, "scan:", err)
		return 1
	}
	if *out == "" {
		_, err = stdout.Write(buf.Bytes())
	} else {
		err = os.WriteFile(*out, buf.Bytes(), 0o644)
	}
	if err != nil {
		fmt.Fprintln(stderr, "scan:", err)
		return 1
	}
	if recs := in.Result.Recommendations; *failOn > 0 && len(recs) > 0 && recs[0].Impact >= *failOn {
		fmt.Fprintf(stderr, "scan: top recommendation impact %d >= --fail-on %d\n", recs[0].Impact, *failOn)
		return 3
	}
	return 0
}

// parseWhen parses an RFC 3339 time or a duration before now; "" is zero.
func parseWhen(s string, now time.Time) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	if d, err := time.ParseDuration(s); err == nil {
		return now.Add(-d), nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("%q is neither RFC 3339 (2026-12-01T09:00:00Z) nor a duration (24h)", s)
	}
	return t, nil
}

// expandLogs turns directories (their files, sorted) and globs into files.
// "-" is stdin and may appear once.
func expandLogs(args []string) ([]string, error) {
	var out []string
	stdin := 0
	for _, a := range args {
		switch {
		case a == "-":
			stdin++
			out = append(out, a)
		case strings.ContainsAny(a, "*?["):
			m, err := filepath.Glob(a)
			if err != nil || len(m) == 0 {
				return nil, fmt.Errorf("--log %s: no files match", a)
			}
			out = append(out, m...)
		default:
			fi, err := os.Stat(a)
			if err != nil || !fi.IsDir() {
				out = append(out, a) // a missing file fails when read, with its error
				continue
			}
			entries, err := os.ReadDir(a)
			if err != nil {
				return nil, err
			}
			n := len(out)
			for _, e := range entries {
				if e.Type().IsRegular() {
					out = append(out, filepath.Join(a, e.Name()))
				}
			}
			if len(out) == n {
				return nil, fmt.Errorf("--log %s: no files in directory", a)
			}
		}
	}
	if stdin > 1 {
		return nil, errors.New("--log - (stdin) can be given once")
	}
	return out, nil
}

// connectHint suggests fixes when a server could not be reached.
func connectHint(err error) string {
	if !ingest.Unreachable(err) {
		return ""
	}
	return "\nIf the replica set advertises names only the cluster resolves (Docker, Kubernetes), " +
		"connect with ?directConnection=true and map each member with --member NAME=ADDR. " +
		"mongo-advisor doctor checks the connection step by step."
}

// redact hides the URI password in msg: driver errors may quote the URI.
func redact(msg, uri string) string {
	_, rest, ok := strings.Cut(uri, "://")
	if !ok {
		return msg
	}
	userinfo, _, ok := strings.Cut(rest, "@")
	if !ok {
		return msg
	}
	_, pw, ok := strings.Cut(userinfo, ":")
	if !ok || pw == "" {
		return msg
	}
	msg = strings.ReplaceAll(msg, pw, "xxxxx")
	if dec, err := url.QueryUnescape(pw); err == nil && dec != pw {
		msg = strings.ReplaceAll(msg, dec, "xxxxx")
	}
	return msg
}

// source is what to read: logs, or system.profile through uri, optionally
// limited to a time window.
type source struct {
	uri          string
	logs, dbs    []string
	maxShapes    int
	since, until time.Time         // zero: unbounded
	remap        map[string]string // member name -> reachable address
}

// hostMap is a repeatable HOST=ADDR flag.
type hostMap map[string]string

func (m hostMap) String() string { return fmt.Sprint(map[string]string(m)) }
func (m hostMap) Set(v string) error {
	host, addr, ok := strings.Cut(v, "=")
	if !ok || host == "" || addr == "" {
		return fmt.Errorf("want HOST=ADDR, got %q", v)
	}
	m[host] = addr
	return nil
}

// collect reads the workload, existing indexes and runs the analysis. With
// logs, uri (if set) is only used to list indexes.
func collect(src source, opts analyze.Options) (report.Input, error) {
	ctx := context.Background()
	in := report.Input{Options: opts}
	g := shape.Grouper{Max: src.maxShapes}
	uri, logs, dbs := src.uri, src.logs, src.dbs
	outside := 0
	add := func(op ingest.Op) {
		if !op.Time.IsZero() && ((!src.since.IsZero() && op.Time.Before(src.since)) || (!src.until.IsZero() && !op.Time.Before(src.until))) {
			outside++
			return
		}
		g.Add(op)
	}

	var client *mongo.Client
	if uri != "" {
		var err error
		client, err = mongo.Connect(options.Client().ApplyURI(uri).SetServerSelectionTimeout(10 * time.Second))
		if err != nil {
			return in, err
		}
		defer func() { _ = client.Disconnect(context.Background()) }()
	}

	if len(logs) > 0 {
		for _, p := range logs {
			if err := readLog(p, &in.Stats, add); err != nil {
				return in, err
			}
			name := p
			if p == "-" {
				name = "stdin"
			}
			in.Sources = append(in.Sources, "log "+name)
		}
	} else {
		// No overall timeout: a large system.profile may take a while.
		var err error
		in.Profiles, err = ingest.ReadProfile(ctx, client, dbs, &in.Stats, add)
		if err != nil {
			return in, err
		}
		in.Sources = append(in.Sources, "system.profile on the connected node")
	}
	in.Shapes, in.Dropped = g.Shapes(), g.Dropped
	if outside > 0 {
		in.Stats.Used -= outside
		if in.Stats.Skipped == nil {
			in.Stats.Skipped = map[string]int{}
		}
		in.Stats.Skipped["outside --since/--until"] = outside
	}

	inferred := analyze.InferIndexes(in.Shapes)
	existing := inferred
	in.IndexSource = "inferred from query plans in the log (only indexes some query used); pass --uri to list them"
	if client != nil {
		existing = map[string][]ingest.Index{}
		failed := 0
		for ns := range inferred { // one entry per collection seen
			db, coll, _ := strings.Cut(ns, ".")
			ixs, err := ingest.ListIndexes(ctx, client, db, coll)
			if err != nil {
				failed++
				ixs = inferred[ns]
			}
			existing[ns] = ixs
		}
		in.IndexSource = "listIndexes on the connected node"
		if failed > 0 {
			in.IndexSource += fmt.Sprintf(" (failed for %d collections; inferred from query plans for those)", failed)
		}
	}
	in.Result = analyze.Analyze(in.Shapes, existing, in.Stats.Inserts, opts)

	if client == nil {
		in.IndexReviewNote = "needs --uri (listIndexes and $indexStats on every member)."
		return in, nil
	}
	reviewDBs := dbs // with --log, review every user database
	stats, err := ingest.ReadIndexStats(ctx, uri, client, reviewDBs, src.remap)
	switch {
	case errors.Is(err, ingest.ErrSharded):
		return in, err
	case err != nil:
		in.IndexReviewNote = "could not read index usage: " + err.Error()
	default:
		f := analyze.ReviewIndexes(stats, in.Result.Recommendations, time.Now(), opts)
		in.Indexes = &f
	}
	return in, nil
}

func readLog(path string, st *ingest.Stats, emit func(ingest.Op)) error {
	f, err := ingest.OpenLog(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if err := ingest.ReadLog(f, st, emit); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}
