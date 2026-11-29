// Package report renders analysis results.
package report

import (
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/anand-codes-with-ai/mongo-advisor/internal/analyze"
	"github.com/anand-codes-with-ai/mongo-advisor/internal/ingest"
	"github.com/anand-codes-with-ai/mongo-advisor/internal/shape"
)

// Input is everything a report shows. It holds no wall-clock time, so the
// same input always renders the same report.
type Input struct {
	Sources     []string // e.g. "log mongod.log", "system.profile (connected node)"
	IndexSource string   // where existing indexes came from
	Stats       ingest.Stats
	Profiles    []ingest.ProfileStatus
	Shapes      []shape.Shape
	Result      analyze.Result
	Options     analyze.Options
}

// Markdown writes the report.
func Markdown(w io.Writer, in Input) error {
	b := &strings.Builder{}
	r := in.Result

	b.WriteString("# mongo-advisor report\n\n")
	writeInput(b, in)

	fmt.Fprintf(b, "## Recommended indexes (%d)\n\n", len(r.Recommendations))
	if len(r.Recommendations) == 0 {
		b.WriteString("None.\n\n")
	} else {
		b.WriteString("| # | Collection | Index | Impact (wasted reads) | Executions | Examined per returned | Why | Current plan |\n")
		b.WriteString("|---|---|---|---:|---:|---:|---|---|\n")
		for i, rec := range r.Recommendations {
			fmt.Fprintf(b, "| %d | `%s.%s` | `%s` | %d | %d | %d | %s | %s |\n", i+1, rec.DB, rec.Coll,
				ingest.KeysString(rec.Keys), rec.Impact, rec.Executions, rec.Examined/max(rec.Returned, 1),
				strings.Join(rec.Reasons, ", "), code(rec.Plans))
		}
		b.WriteString("\nImpact is the reads beyond what the queries returned, summed over the\n" +
			"executions seen. It is a ranking, not a guaranteed saving.\n\n")
		for i, rec := range r.Recommendations {
			fmt.Fprintf(b, "**%d.** `%s.%s` `%s` serves:\n\n", i+1, rec.DB, rec.Coll, ingest.KeysString(rec.Keys))
			for _, s := range rec.Shapes {
				fmt.Fprintf(b, "- `%s`\n", s)
			}
			for _, n := range rec.Notes {
				fmt.Fprintf(b, "- Note: %s\n", n)
			}
			b.WriteString("\n")
		}

		b.WriteString("### Commands\n\n")
		b.WriteString("Review before running. mongo-advisor never creates indexes itself. Building an\n" +
			"index on a large collection takes time and I/O: plan it (rolling builds on\n" +
			"replica sets), and check the new plan with `explain()` afterwards. Every index\n" +
			"also slows writes to its collection.\n\n```js\n")
		for i, rec := range r.Recommendations {
			fmt.Fprintf(b, "// %d. impact %d\n", i+1, rec.Impact)
			fmt.Fprintf(b, "db.getSiblingDB(%s).getCollection(%s).createIndex(%s)\n",
				strconv.Quote(rec.DB), strconv.Quote(rec.Coll), jsKeys(rec.Keys))
		}
		b.WriteString("```\n\n")
	}

	if len(r.AlreadyIndexed) > 0 {
		fmt.Fprintf(b, "## Already indexed but still slow (%d)\n\n", len(r.AlreadyIndexed))
		b.WriteString("An existing index fits these shapes, yet they read far more than they return:\n" +
			"the planner may pick another plan, or the indexed fields are not selective.\n" +
			"Check them with `explain()`.\n\n")
		b.WriteString("| Shape | Fitting index | Wasted reads | Why |\n|---|---|---:|---|\n")
		for _, a := range r.AlreadyIndexed {
			name := a.Index.Name
			if name == "" {
				name = ingest.KeysString(a.Index.Keys)
			}
			fmt.Fprintf(b, "| `%s` | `%s` | %d | %s |\n", a.Shape.Key, name, a.Waste, a.Reason)
		}
		b.WriteString("\n")
	}

	if len(r.Unsupported) > 0 {
		fmt.Fprintf(b, "## Not analyzed (%d)\n\n", len(r.Unsupported))
		b.WriteString("v0.1 does not build indexes for these query forms.\n\n")
		b.WriteString("| Shape | Executions | Wasted reads |\n|---|---:|---:|\n")
		for _, s := range r.Unsupported {
			fmt.Fprintf(b, "| `%s` | %d | %d |\n", s.Key, s.Count, analyze.Waste(s))
		}
		b.WriteString("\n")
	}

	fmt.Fprintf(b, "%d other shapes read under %d wasted documents per execution with no in-memory sort.\n",
		r.Efficient, in.Options.MinWaste)

	_, err := io.WriteString(w, b.String())
	return err
}

func writeInput(b *strings.Builder, in Input) {
	b.WriteString("## Input\n\n")
	for _, s := range in.Sources {
		fmt.Fprintf(b, "- Source: %s\n", s)
	}
	first, last := window(in.Shapes)
	if !first.IsZero() {
		fmt.Fprintf(b, "- Window: %s to %s (%s)\n", first.UTC().Format(time.RFC3339),
			last.UTC().Format(time.RFC3339), last.Sub(first).Round(time.Second))
	}
	fmt.Fprintf(b, "- %d operations in %d query shapes (%d records read)\n", in.Stats.Used, len(in.Shapes), in.Stats.Records)
	reasons := make([]string, 0, len(in.Stats.Skipped))
	for r := range in.Stats.Skipped {
		reasons = append(reasons, r)
	}
	sort.Strings(reasons)
	for _, r := range reasons {
		fmt.Fprintf(b, "  - skipped %d: %s\n", in.Stats.Skipped[r], r)
	}
	for _, p := range in.Profiles {
		fmt.Fprintf(b, "- Profiler on `%s`: level %d, slowms %d, sampleRate %g, %d entries\n",
			p.DB, p.Level, p.SlowMS, p.SampleRate, p.Entries)
	}
	fmt.Fprintf(b, "- Existing indexes: %s\n\n", in.IndexSource)

	b.WriteString("Limits of this data:\n\n" +
		"- Only operations slower than `slowms` (after `slowOpSampleRate` sampling) are\n" +
		"  logged or profiled, so counts are of recorded operations, not all traffic.\n" +
		"- The profiler and the log are per node. Queries served by other replica set\n" +
		"  members are not seen.\n\n")
}

func window(shapes []shape.Shape) (first, last time.Time) {
	for _, s := range shapes {
		if !s.First.IsZero() && (first.IsZero() || s.First.Before(first)) {
			first = s.First
		}
		if s.Last.After(last) {
			last = s.Last
		}
	}
	return first, last
}

// jsKeys renders a key pattern as a mongosh object with quoted field names.
func jsKeys(keys []ingest.IndexKey) string {
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = strconv.Quote(k.Path) + ": " + strconv.Itoa(k.Dir)
	}
	return "{ " + strings.Join(parts, ", ") + " }"
}

func code(items []string) string {
	if len(items) == 0 {
		return "-"
	}
	out := make([]string, len(items))
	for i, s := range items {
		out[i] = "`" + s + "`"
	}
	return strings.Join(out, ", ")
}
