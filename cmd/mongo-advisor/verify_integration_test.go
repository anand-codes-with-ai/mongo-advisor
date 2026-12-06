//go:build integration

package main

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/anand-codes-with-ai/mongo-advisor/internal/analyze"
	"github.com/anand-codes-with-ai/mongo-advisor/internal/ingest"
	"github.com/anand-codes-with-ai/mongo-advisor/internal/shape"
	"github.com/anand-codes-with-ai/mongo-advisor/internal/workload"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// TestRecommendationsFixWorkload is the end-to-end check: run the bad
// workload, apply exactly what the advisor recommends, run it again, and
// require every recommended shape to read at least 10x less with no
// in-memory sort, and the advisor to have nothing left to recommend.
func TestRecommendationsFixWorkload(t *testing.T) {
	uri := os.Getenv("MONGO_URI")
	if uri == "" {
		uri = "mongodb://localhost:27017/?directConnection=true"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Disconnect(context.Background()) }()

	if err := workload.Seed(ctx, client); err != nil {
		t.Fatal(err)
	}
	if err := workload.Run(ctx, client); err != nil {
		t.Fatal(err)
	}
	before, err := collect(source{uri: uri, dbs: []string{workload.DB}}, analyze.DefaultOptions)
	if err != nil {
		t.Fatal(err)
	}

	var got []string
	for _, r := range before.Result.Recommendations {
		got = append(got, r.Coll+" "+ingest.KeysString(r.Keys)+" "+r.Collation)
	}
	want := []string{
		"orders { customerId: 1, status: 1 } ",               // A + D + I_count + P_or branch
		"orders { region: 1, createdAt: 1 } ",                // C + P_or branch
		"orders { region: 1, status: 1, total: -1 } ",        // E
		"orders { status: 1, createdAt: -1, total: 1 } ",     // B
		`users { username: 1 } {"locale":"en","strength":2}`, // J_collation
		"events { deviceId: 1, kind: 1 } ",                   // L_delete + K_update
		"events { deviceId: 1, ts: -1 } ",                    // M_find_and_modify
		"events { kind: 1, deviceId: 1 } ",                   // O_distinct + N_count
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("recommendations:\n got %q\nwant %q", got, want)
	}

	for _, r := range before.Result.Recommendations {
		keys := bson.D{}
		for _, k := range r.Keys {
			keys = append(keys, bson.E{Key: k.Path, Value: k.Dir})
		}
		spec := bson.D{{Key: "key", Value: keys}, {Key: "name", Value: analyze.IndexName(r)}}
		if r.Collation != "" {
			var c bson.D
			if err := bson.UnmarshalExtJSON([]byte(r.Collation), false, &c); err != nil {
				t.Fatal(err)
			}
			spec = append(spec, bson.E{Key: "collation", Value: c})
		}
		cmd := bson.D{{Key: "createIndexes", Value: r.Coll}, {Key: "indexes", Value: bson.A{spec}}}
		if err := client.Database(r.DB).RunCommand(ctx, cmd).Err(); err != nil {
			t.Fatal(err)
		}
	}
	if err := workload.ResetProfile(ctx, client); err != nil {
		t.Fatal(err)
	}
	if err := workload.Run(ctx, client); err != nil {
		t.Fatal(err)
	}
	after, err := collect(source{uri: uri, dbs: []string{workload.DB}}, analyze.DefaultOptions)
	if err != nil {
		t.Fatal(err)
	}

	afterByKey := map[string]shape.Shape{}
	for _, s := range after.Shapes {
		afterByKey[s.Key] = s
	}
	perExec := func(s shape.Shape) int64 { return max(s.KeysExamined, s.DocsExamined) / max(s.Count, 1) }
	msPerExec := func(s shape.Shape) float64 { return float64(s.Millis) / float64(max(s.Count, 1)) }
	for _, r := range before.Result.Recommendations {
		for _, key := range r.Shapes {
			var b shape.Shape
			for _, s := range before.Shapes {
				if s.Key == key {
					b = s
				}
			}
			a, ok := afterByKey[key]
			if !ok {
				t.Errorf("%s missing after applying indexes", key)
				continue
			}
			// Printed with -v; the README's before/after table comes from these lines in CI.
			t.Logf("RESULT %s | examined/exec %d -> %d | ms/exec %.1f -> %.1f | plan %v",
				key, perExec(b), perExec(a), msPerExec(b), msPerExec(a), a.Plans)
			if perExec(a)*10 > perExec(b) {
				t.Errorf("%s: examined/exec %d -> %d, want at least 10x less", key, perExec(b), perExec(a))
			}
			if a.SortStages > 0 {
				t.Errorf("%s: still has an in-memory sort", key)
			}
		}
	}
	if n := len(after.Result.Recommendations); n != 0 {
		t.Errorf("after applying, %d recommendations remain: %+v", n, after.Result.Recommendations)
	}
}
