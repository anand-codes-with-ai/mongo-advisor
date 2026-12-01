package report

import (
	"bytes"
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
				Sources:         []string{"log `" + name + "`"},
				IndexSource:     "inferred from query plans in the log (only indexes some query used)",
				Stats:           st,
				Shapes:          shapes,
				Result:          analyze.Analyze(shapes, analyze.InferIndexes(shapes), analyze.DefaultOptions),
				Options:         analyze.DefaultOptions,
				IndexReviewNote: "needs --uri (listIndexes and $indexStats on every member).",
			}
			var buf bytes.Buffer
			if err := Markdown(&buf, in); err != nil {
				t.Fatal(err)
			}

			golden := filepath.Join("..", "..", "testdata", "golden", "report-"+v+".md")
			if *update {
				if err := os.WriteFile(golden, buf.Bytes(), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatalf("%v (run go test ./internal/report -update)", err)
			}
			if !bytes.Equal(buf.Bytes(), want) {
				t.Errorf("report differs from %s; run go test ./internal/report -update and review the diff\n%s", golden, buf.String())
			}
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
	golden := filepath.Join("..", "..", "testdata", "golden", "report-index-review.md")
	if *update {
		if err := os.WriteFile(golden, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buf.Bytes(), want) {
		t.Errorf("report differs from %s\n%s", golden, buf.String())
	}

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
