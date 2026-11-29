// Command mongo-advisor recommends indexes to create and drop for a
// self-hosted MongoDB workload.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
)

// version is overridden at release time via -ldflags "-X main.version=...".
var version = "dev"

const usage = `Usage:
  mongo-advisor scan (--uri URI | --log FILE) [--format markdown|json] [--out FILE]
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
		return scan(args[1:], stderr)
	case "-h", "--help", "help":
		fmt.Fprint(stdout, usage)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown command %q\n%s", args[0], usage)
		return 2
	}
}

func scan(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("scan", flag.ContinueOnError)
	fs.SetOutput(stderr)
	uri := fs.String("uri", "", "MongoDB connection URI (reads system.profile and index stats)")
	logFile := fs.String("log", "", "mongod logv2 file to analyze offline")
	format := fs.String("format", "markdown", "output format: markdown or json")
	fs.String("out", "", "write report to FILE instead of stdout")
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
	if (*uri == "") == (*logFile == "") {
		fmt.Fprintln(stderr, "exactly one of --uri or --log is required")
		return 2
	}
	if *format != "markdown" && *format != "json" {
		fmt.Fprintf(stderr, "invalid --format %q: want markdown or json\n", *format)
		return 2
	}
	fmt.Fprintln(stderr, "scan: not implemented yet")
	return 1
}
