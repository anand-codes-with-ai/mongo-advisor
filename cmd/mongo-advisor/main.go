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
	"os"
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
  mongo-advisor scan --uri URI [--db NAME]... [flags]
  mongo-advisor scan --log FILE [--log FILE]... [--uri URI] [flags]

Flags: --min-waste N, --format markdown|json, --out FILE. See scan -h.
  mongo-advisor version
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run returns the process exit code: 0 ok, 1 runtime error, 2 usage error.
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
	uri := fs.String("uri", "", "MongoDB connection URI: reads system.profile, or with --log only lists indexes")
	fs.Var(&logs, "log", "mongod logv2 file to analyze, .gz ok (repeatable)")
	fs.Var(&dbs, "db", "database whose system.profile to read (repeatable; default: all with profiling on)")
	minWaste := fs.Int64("min-waste", analyze.DefaultOptions.MinWaste, "recommend for shapes averaging at least this many wasted reads per execution")
	minWindow := fs.Duration("min-window", analyze.DefaultOptions.MinWindow, "with --uri: index usage observed for less than this on any member is 'not enough data', not unused")
	maxShapes := fs.Int("max-shapes", 50000, "analyze at most this many distinct query shapes; operations of further new shapes are counted, not analyzed (0: no cap)")
	format := fs.String("format", "markdown", "output format: markdown or json")
	out := fs.String("out", "", "write report to FILE instead of stdout")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	switch {
	case fs.NArg() > 0:
		fmt.Fprintf(stderr, "unexpected arguments: %v\n", fs.Args())
		return 2
	case *uri == "" && len(logs) == 0:
		fmt.Fprintln(stderr, "--uri or --log is required")
		return 2
	case len(dbs) > 0 && (*uri == "" || len(logs) > 0):
		fmt.Fprintln(stderr, "--db only applies when reading system.profile (--uri without --log)")
		return 2
	case *minWaste < 0 || *minWindow < 0 || *maxShapes < 0:
		fmt.Fprintln(stderr, "--min-waste, --min-window and --max-shapes must be >= 0")
		return 2
	case *format != "markdown" && *format != "json":
		fmt.Fprintf(stderr, "invalid --format %q: want markdown or json\n", *format)
		return 2
	}

	in, err := collect(*uri, logs, dbs, *maxShapes, analyze.Options{MinWaste: *minWaste, MinWindow: *minWindow})
	if err != nil {
		fmt.Fprintln(stderr, "scan:", err)
		return 1
	}
	var buf bytes.Buffer
	render := report.Markdown
	if *format == "json" {
		render = report.JSON
	}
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
	return 0
}

// collect reads the workload, existing indexes and runs the analysis. With
// logs, uri (if set) is only used to list indexes.
func collect(uri string, logs, dbs []string, maxShapes int, opts analyze.Options) (report.Input, error) {
	ctx := context.Background()
	in := report.Input{Options: opts}
	g := shape.Grouper{Max: maxShapes}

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
			if err := readLog(p, &in.Stats, g.Add); err != nil {
				return in, err
			}
			in.Sources = append(in.Sources, "log "+p)
		}
	} else {
		// No overall timeout: a large system.profile may take a while.
		var err error
		in.Profiles, err = ingest.ReadProfile(ctx, client, dbs, &in.Stats, g.Add)
		if err != nil {
			return in, err
		}
		in.Sources = append(in.Sources, "system.profile on the connected node")
	}
	in.Shapes, in.Dropped = g.Shapes(), g.Dropped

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
	stats, err := ingest.ReadIndexStats(ctx, uri, client, reviewDBs)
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
