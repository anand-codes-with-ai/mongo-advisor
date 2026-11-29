package report

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"testing"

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
				Sources:     []string{"log `" + name + "`"},
				IndexSource: "inferred from query plans in the log (only indexes some query used)",
				Stats:       st,
				Shapes:      shapes,
				Result:      analyze.Analyze(shapes, analyze.InferIndexes(shapes), analyze.DefaultOptions),
				Options:     analyze.DefaultOptions,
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
