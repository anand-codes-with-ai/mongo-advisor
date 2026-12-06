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
	Dropped     int64 // operations of shapes past the --max-shapes cap
	Result      analyze.Result
	Options     analyze.Options

	// Indexes is the existing-index review; nil when it was not run, with
	// IndexReviewNote saying why.
	Indexes         *analyze.IndexFindings
	IndexReviewNote string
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
		b.WriteString("| # | Collection | Index | Impact (wasted reads) | Executions | Examined per result | Why | Current plan |\n")
		b.WriteString("|---|---|---|---:|---:|---:|---|---|\n")
		for i, rec := range r.Recommendations {
			fmt.Fprintf(b, "| %d | `%s.%s` | `%s` | %d | %d | %d | %s | %s |\n", i+1, rec.DB, rec.Coll,
				recIndex(rec), rec.Impact, rec.Executions, rec.Examined/max(rec.Returned, 1),
				strings.Join(rec.Reasons, ", "), code(rec.Plans))
		}
		b.WriteString("\nImpact is the reads beyond what the operations needed, summed over the\n" +
			"executions seen: beyond the documents returned (find, aggregate), matched\n" +
			"(update) or deleted (delete). A count or distinct needs no document reads\n" +
			"at all with the right index. Impact is a ranking, not a guaranteed saving.\n\n")
		for i, rec := range r.Recommendations {
			fmt.Fprintf(b, "**%d.** `%s.%s` `%s` serves:\n\n", i+1, rec.DB, rec.Coll, recIndex(rec))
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
		writeCreates(b, r.Recommendations)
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
		b.WriteString("No index is suggested for these shapes; the reason is in parentheses.\n\n")
		b.WriteString("| Shape | Executions | Wasted reads |\n|---|---:|---:|\n")
		for _, s := range r.Unsupported {
			fmt.Fprintf(b, "| `%s` | %d | %d |\n", s.Key, s.Count, analyze.Waste(s))
		}
		b.WriteString("\n")
	}

	fmt.Fprintf(b, "%d other shapes read under %d wasted documents per execution with no in-memory sort.\n\n",
		r.Efficient, in.Options.MinWaste)

	writeIndexReview(b, in)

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
	if n := inserts(in.Stats); n > 0 {
		fmt.Fprintf(b, "- %d insert commands, counted as write load only\n", n)
	}
	if in.Dropped > 0 {
		fmt.Fprintf(b, "  - not analyzed %d: new query shapes past the --max-shapes cap\n", in.Dropped)
	}
	for _, p := range in.Profiles {
		if p.LevelError != "" {
			fmt.Fprintf(b, "- Profiler on `%s`: settings unknown (%s), %d entries\n", p.DB, p.LevelError, p.Entries)
			continue
		}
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

func inserts(st ingest.Stats) int {
	n := 0
	for _, c := range st.Inserts {
		n += c
	}
	return n
}

// recIndex renders a recommended index with its collation, if any.
func recIndex(r analyze.Recommendation) string {
	if r.Collation == "" {
		return ingest.KeysString(r.Keys)
	}
	return ingest.KeysString(r.Keys) + " collation " + r.Collation
}

func createCommand(r analyze.Recommendation) string {
	opts := ""
	if r.Collation != "" {
		// An explicit name: the default one (a_1) may already be taken by the
		// same keys without this collation.
		opts = fmt.Sprintf(", { name: %s, collation: %s }", strconv.Quote(analyze.IndexName(r)), r.Collation)
	}
	return fmt.Sprintf("db.getSiblingDB(%s).getCollection(%s).createIndex(%s%s)",
		strconv.Quote(r.DB), strconv.Quote(r.Coll), jsKeys(r.Keys), opts)
}

func indexCommand(db, coll, verb, name string) string {
	return fmt.Sprintf("db.getSiblingDB(%s).getCollection(%s).%s(%s)",
		strconv.Quote(db), strconv.Quote(coll), verb, strconv.Quote(name))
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

func writeIndexReview(b *strings.Builder, in Input) {
	b.WriteString("## Existing index review\n\n")
	f := in.Indexes
	if f == nil {
		fmt.Fprintf(b, "Skipped: %s\n", in.IndexReviewNote)
		return
	}
	b.WriteString("Members read for `$indexStats`:\n\n")
	for _, m := range f.Members {
		host := m.Host
		if host == "" {
			host = "(standalone)"
		}
		if m.Err != "" {
			fmt.Fprintf(b, "- `%s` %s: **not read**: %s\n", host, m.State, m.Err)
		} else {
			fmt.Fprintf(b, "- `%s` %s\n", host, m.State)
		}
	}
	b.WriteString("\n")
	if !f.Complete {
		b.WriteString("**Unused-index detection is incomplete**: not every member could be read, and\n" +
			"an index unused on one node may serve reads on another. No index is reported\n" +
			"as unused.\n\n")
	}

	fmt.Fprintf(b, "### Redundant indexes (%d)\n\n", len(f.Redundant))
	if len(f.Redundant) > 0 {
		b.WriteString("Each is a prefix of a longer index, which can serve the same queries.\n\n")
		b.WriteString("| Collection | Index | Covered by |\n|---|---|---|\n")
		for _, r := range f.Redundant {
			cover := fmt.Sprintf("`%s` `%s`", r.CoveredBy.Name, ingest.KeysString(r.CoveredBy.Keys))
			if r.ByRecommendation > 0 {
				cover = fmt.Sprintf("recommendation #%d `%s`, once created", r.ByRecommendation, ingest.KeysString(r.CoveredBy.Keys))
			}
			fmt.Fprintf(b, "| `%s.%s` | %s | %s |\n", r.DB, r.Coll, ixName(r.Index), cover)
		}
		b.WriteString("\n")
	}

	fmt.Fprintf(b, "### Unused indexes (%d)\n\n", len(f.Unused))
	if len(f.Unused) > 0 {
		fmt.Fprintf(b, "No operations on any member for at least %s.\n\n", analyze.FormatWindow(f.MinWindow))
		writeIdle(b, f.Unused)
	}
	if len(f.NotEnoughData) > 0 {
		fmt.Fprintf(b, "### Not enough data yet (%d)\n\n", len(f.NotEnoughData))
		fmt.Fprintf(b, "No operations seen, but some member has counted for less than %s (stats\n"+
			"reset on restart). Re-run later before deciding.\n\n", analyze.FormatWindow(f.MinWindow))
		writeIdle(b, f.NotEnoughData)
	}
	if len(f.Kept) > 0 {
		fmt.Fprintf(b, "### Kept despite no use (%d)\n\n", len(f.Kept))
		b.WriteString("| Collection | Index | Why kept |\n|---|---|---|\n")
		for _, k := range f.Kept {
			fmt.Fprintf(b, "| `%s.%s` | %s | %s |\n", k.DB, k.Coll, ixName(k.Index), k.Reason)
		}
		b.WriteString("\n")
	}

	writeDropCommands(b, f)
}

func writeIdle(b *strings.Builder, idle []analyze.IdleIndex) {
	b.WriteString("| Collection | Index | Observed for | Ops per member |\n|---|---|---|---|\n")
	for _, i := range idle {
		var ops []string
		for _, u := range i.Usage {
			ops = append(ops, fmt.Sprintf("`%s`: %d", u.Host, u.Ops))
		}
		fmt.Fprintf(b, "| `%s.%s` | %s | %s | %s |\n", i.DB, i.Coll, ixName(i.Index),
			analyze.FormatWindow(i.Window), strings.Join(ops, ", "))
	}
	b.WriteString("\n")
}

type drop struct {
	db, coll string
	ix       ingest.Index
	why      string
}

// dropList is every index the review suggests dropping, once each.
func dropList(f *analyze.IndexFindings) []drop {
	var drops []drop
	seen := map[string]bool{}
	add := func(db, coll string, ix ingest.Index, why string) {
		k := db + "." + coll + "." + ix.Name
		if !seen[k] {
			seen[k] = true
			drops = append(drops, drop{db, coll, ix, why})
		}
	}
	for _, r := range f.Redundant {
		why := "redundant with " + r.CoveredBy.Name
		if r.ByRecommendation > 0 {
			why = fmt.Sprintf("redundant once recommendation #%d exists: create it first", r.ByRecommendation)
		}
		add(r.DB, r.Coll, r.Index, why)
	}
	for _, u := range f.Unused {
		add(u.DB, u.Coll, u.Index, "unused for "+analyze.FormatWindow(u.Window))
	}
	return drops
}

func writeDropCommands(b *strings.Builder, f *analyze.IndexFindings) {
	drops := dropList(f)
	if len(drops) == 0 {
		return
	}
	b.WriteString("### Drop commands\n\n")
	b.WriteString("Commented out on purpose. Hide first (reversible with `unhideIndex`), watch\n" +
		"for slower queries for a while, then drop.\n\n```js\n")
	writeDrops(b, drops)
	b.WriteString("```\n")
}

func writeCreates(b *strings.Builder, recs []analyze.Recommendation) {
	for i, rec := range recs {
		fmt.Fprintf(b, "// %d. impact %d\n", i+1, rec.Impact)
		fmt.Fprintln(b, createCommand(rec))
	}
}

// writeDrops writes drop commands commented out: hide first, then drop.
func writeDrops(b *strings.Builder, drops []drop) {
	for _, d := range drops {
		fmt.Fprintf(b, "// %s.%s %s: %s\n", d.db, d.coll, d.ix.Name, d.why)
		if !d.ix.Hidden {
			fmt.Fprintf(b, "// %s\n", indexCommand(d.db, d.coll, "hideIndex", d.ix.Name))
		}
		fmt.Fprintf(b, "// %s\n", indexCommand(d.db, d.coll, "dropIndex", d.ix.Name))
	}
}

func ixName(ix ingest.Index) string {
	s := fmt.Sprintf("`%s` `%s`", ix.Name, ingest.KeysString(ix.Keys))
	if ix.Hidden {
		s += " (hidden)"
	}
	return s
}
