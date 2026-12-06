package report

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/anand-codes-with-ai/mongo-advisor/internal/analyze"
	"github.com/anand-codes-with-ai/mongo-advisor/internal/ingest"
	"github.com/anand-codes-with-ai/mongo-advisor/internal/shape"
)

var update = flag.Bool("update", false, "rewrite golden files")

// TestMarkdownGolden renders the report for each real log fixture, with
// indexes inferred from plans (the --log only path).
func TestMarkdownGolden(t *testing.T) {
	for _, v := range []string{"6.0", "7.0", "8.2"} {
		t.Run(v, func(t *testing.T) {
			name := "mongod-" + v + ".log"
			f, err := ingest.OpenLog(filepath.Join("..", "..", "testdata", "logv2", name))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = f.Close() }()
			var g shape.Grouper
			var st ingest.Stats
			if err := ingest.ReadLog(f, &st, g.Add); err != nil {
				t.Fatal(err)
			}
			shapes := g.Shapes()
			in := Input{
				Sources:         []string{"log " + name},
				IndexSource:     "inferred from query plans in the log (only indexes some query used)",
				Stats:           st,
				Shapes:          shapes,
				Result:          analyze.Analyze(shapes, analyze.InferIndexes(shapes), st.Inserts, analyze.DefaultOptions),
				Options:         analyze.DefaultOptions,
				IndexReviewNote: "needs --uri (listIndexes and $indexStats on every member).",
			}
			var buf bytes.Buffer
			if err := Markdown(&buf, in); err != nil {
				t.Fatal(err)
			}

			checkGolden(t, "report-"+v+".md", buf.Bytes())
			checkJSONGolden(t, "report-"+v+".json", in)
		})
	}
}

// TestIndexReviewGolden renders the existing-index review from synthetic
// $indexStats with every kind of finding.
func TestIndexReviewGolden(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	ix := func(name string, keys []ingest.IndexKey, days int, ops ...int64) ingest.IndexUsage {
		u := ingest.IndexUsage{DB: "shop", Coll: "orders", Index: ingest.Index{Name: name, Keys: keys}}
		for i, n := range ops {
			host := []string{"db1:27017", "db2:27017"}[i]
			u.Usage = append(u.Usage, ingest.MemberUsage{Host: host, Ops: n, Since: now.Add(-time.Duration(days) * 24 * time.Hour)})
		}
		return u
	}
	k := func(kv ...any) []ingest.IndexKey {
		var out []ingest.IndexKey
		for i := 0; i < len(kv); i += 2 {
			out = append(out, ingest.IndexKey{Path: kv[i].(string), Dir: kv[i+1].(int)})
		}
		return out
	}
	unique := ix("sku_1", k("sku", 1), 30, 0, 0)
	unique.Unique = true
	hidden := ix("old_1", k("old", 1), 30, 0, 0)
	hidden.Hidden = true
	stats := ingest.IndexStats{
		Members: []ingest.Member{{Host: "db1:27017", State: "PRIMARY"}, {Host: "db2:27017", State: "SECONDARY"}},
		Indexes: []ingest.IndexUsage{
			ix("_id_", k("_id", 1), 30, 9, 9),
			ix("customer_1", k("customer", 1), 30, 5, 0),
			ix("customer_1_date_-1", k("customer", 1, "date", -1), 30, 7, 7),
			ix("status_1", k("status", 1), 30, 3, 3),
			ix("coupon_1", k("coupon", 1), 30, 0, 0),
			ix("promo_1", k("promo", 1), 3, 0, 0),
			unique, hidden,
		},
	}
	recs := []analyze.Recommendation{{DB: "shop", Coll: "orders", Keys: k("status", 1, "date", -1), Impact: 1000, Executions: 10, Reasons: []string{"COLLSCAN"}}}
	f := analyze.ReviewIndexes(stats, recs, now, analyze.DefaultOptions)
	in := Input{
		Sources:     []string{"system.profile on the connected node"},
		IndexSource: "listIndexes on the connected node",
		Result:      analyze.Result{Recommendations: recs},
		Options:     analyze.DefaultOptions,
		Indexes:     &f,
	}
	var buf bytes.Buffer
	if err := Markdown(&buf, in); err != nil {
		t.Fatal(err)
	}
	checkGolden(t, "report-index-review.md", buf.Bytes())
	checkJSONGolden(t, "report-index-review.json", in)
	buf.Reset()
	if err := Script(&buf, in); err != nil {
		t.Fatal(err)
	}
	checkGolden(t, "report-index-review.js", buf.Bytes())

	// With a member unreadable, nothing may be called unused.
	stats.Members[1].Err = "connection refused"
	f = analyze.ReviewIndexes(stats, recs, now, analyze.DefaultOptions)
	in.Indexes = &f
	buf.Reset()
	if err := Markdown(&buf, in); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(buf.Bytes(), []byte("Unused-index detection is incomplete")) ||
		bytes.Contains(buf.Bytes(), []byte("dropIndex(\"coupon_1\")")) {
		t.Errorf("incomplete stats rendered wrongly:\n%s", buf.String())
	}
}

// checkGolden compares got with testdata/golden/name, rewriting it with -update.
func checkGolden(t *testing.T, name string, got []byte) {
	t.Helper()
	golden := filepath.Join("..", "..", "testdata", "golden", name)
	if *update {
		if err := os.WriteFile(golden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("%v (run go test ./internal/report -update)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("output differs from %s; run go test ./internal/report -update and review the diff\n%s", golden, got)
	}
}

// checkJSONGolden renders in as JSON, checks it parses with no null lists,
// and compares it with its golden file.
func checkJSONGolden(t *testing.T, name string, in Input) {
	t.Helper()
	var buf bytes.Buffer
	if err := JSON(&buf, in); err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(buf.Bytes(), &parsed); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	for _, k := range []string{"recommendations", "already_indexed", "unsupported"} {
		if _, ok := parsed[k].([]any); !ok {
			t.Errorf("%s: %q is not a list: %v", name, k, parsed[k])
		}
	}
	if parsed["schema_version"] != float64(SchemaVersion) {
		t.Errorf("schema_version = %v", parsed["schema_version"])
	}
	checkGolden(t, name, buf.Bytes())
}
