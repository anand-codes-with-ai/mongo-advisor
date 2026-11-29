// Command mongo-advisor recommends indexes to create and drop for a
// self-hosted MongoDB workload.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/anand-codes-with-ai/mongo-advisor/internal/ingest"
	"github.com/anand-codes-with-ai/mongo-advisor/internal/shape"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// version is overridden at release time via -ldflags "-X main.version=...".
var version = "dev"

const usage = `Usage:
  mongo-advisor scan --uri URI [--db NAME]... [--format markdown|json] [--out FILE]
  mongo-advisor scan --log FILE [--log FILE]... [--format markdown|json] [--out FILE]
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
		fmt.Fprintln(stdout, version)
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
	uri := fs.String("uri", "", "MongoDB connection URI (reads system.profile)")
	fs.Var(&logs, "log", "mongod logv2 file to analyze offline, .gz ok (repeatable)")
	fs.Var(&dbs, "db", "with --uri: database to read (repeatable; default: all with profiling on)")
	format := fs.String("format", "markdown", "output format: markdown or json")
	out := fs.String("out", "", "write report to FILE instead of stdout")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "unexpected arguments: %v\n", fs.Args())
		return 2
	}
	if (*uri == "") == (len(logs) == 0) {
		fmt.Fprintln(stderr, "exactly one of --uri or --log is required")
		return 2
	}
	if len(dbs) > 0 && *uri == "" {
		fmt.Fprintln(stderr, "--db requires --uri")
		return 2
	}
	if *format != "markdown" && *format != "json" {
		fmt.Fprintf(stderr, "invalid --format %q: want markdown or json\n", *format)
		return 2
	}
	if *format == "json" {
		fmt.Fprintln(stderr, "--format json: not implemented yet")
		return 1
	}

	var (
		g        shape.Grouper
		st       ingest.Stats
		statuses []ingest.ProfileStatus
		err      error
	)
	ctx := context.Background()
	if *uri != "" {
		statuses, err = readProfile(ctx, *uri, dbs, &st, g.Add)
	} else {
		err = readLogs(logs, &st, g.Add)
	}
	if err != nil {
		fmt.Fprintln(stderr, "scan:", err)
		return 1
	}

	w := stdout
	if *out != "" {
		f, err := os.Create(*out)
		if err != nil {
			fmt.Fprintln(stderr, "scan:", err)
			return 1
		}
		defer func() { _ = f.Close() }()
		w = f
	}
	writeShapes(w, g.Shapes(), st, statuses)
	return 0
}

func readLogs(paths []string, st *ingest.Stats, emit func(ingest.Op)) error {
	for _, p := range paths {
		f, err := ingest.OpenLog(p)
		if err != nil {
			return err
		}
		err = ingest.ReadLog(f, st, emit)
		_ = f.Close()
		if err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
	}
	return nil
}

// readProfile has no overall timeout: a large system.profile may take a while.
func readProfile(ctx context.Context, uri string, dbs []string, st *ingest.Stats, emit func(ingest.Op)) ([]ingest.ProfileStatus, error) {
	client, err := mongo.Connect(options.Client().ApplyURI(uri).SetServerSelectionTimeout(10 * time.Second))
	if err != nil {
		return nil, err
	}
	defer func() { _ = client.Disconnect(context.Background()) }()
	return ingest.ReadProfile(ctx, client, dbs, st, emit)
}

// writeShapes is a temporary plain-text listing; the Milestone 3 report
// replaces it.
func writeShapes(w io.Writer, shapes []shape.Shape, st ingest.Stats, statuses []ingest.ProfileStatus) {
	sort.SliceStable(shapes, func(i, j int) bool { return shapes[i].DocsExamined > shapes[j].DocsExamined })
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "DOCS EXAMINED\tRETURNED\tCOUNT\tGETMORES\tCOLLSCAN\tSORT\tPLAN\tSHAPE")
	for _, s := range shapes {
		fmt.Fprintf(tw, "%d\t%d\t%d\t%d\t%d\t%d\t%s\t%s\n",
			s.DocsExamined, s.NReturned, s.Count, s.GetMores, s.Collscans, s.SortStages, topPlan(s.Plans), s.Key)
	}
	_ = tw.Flush()

	fmt.Fprintf(w, "\n%d shapes from %d operations (%d records read).\n", len(shapes), st.Used, st.Records)
	reasons := make([]string, 0, len(st.Skipped))
	for r := range st.Skipped {
		reasons = append(reasons, r)
	}
	sort.Strings(reasons)
	for _, r := range reasons {
		fmt.Fprintf(w, "  skipped %d: %s\n", st.Skipped[r], r)
	}
	for _, p := range statuses {
		fmt.Fprintf(w, "Profiler %s: level %d, slowms %d, sampleRate %g, %d entries, %s .. %s\n",
			p.DB, p.Level, p.SlowMS, p.SampleRate, p.Entries,
			p.First.UTC().Format(time.RFC3339), p.Last.UTC().Format(time.RFC3339))
	}
	if len(statuses) > 0 {
		fmt.Fprintln(w, "Note: system.profile is per node; only the connected node was read.")
	}
}

func topPlan(plans map[string]int64) string {
	best, n := "-", int64(0)
	for p, c := range plans {
		if c > n || (c == n && p < best) {
			best, n = p, c
		}
	}
	return best
}
