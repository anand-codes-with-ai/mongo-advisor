//go:build integration

package ingest_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/anand-codes-with-ai/mongo-advisor/internal/ingest"
	"github.com/anand-codes-with-ai/mongo-advisor/internal/shape"
	"github.com/anand-codes-with-ai/mongo-advisor/internal/workload"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// TestLogAndProfileAgree runs the workload, ingests it from both the profiler
// and the log, and checks both give the expected shapes and counts.
func TestLogAndProfileAgree(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	client, err := mongo.Connect(options.Client().ApplyURI(env("MONGO_URI", "mongodb://localhost:27017/?directConnection=true")))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Disconnect(context.Background()) }()

	if err := workload.Seed(ctx, client); err != nil {
		t.Fatal(err)
	}
	// The log file keeps earlier runs; only ops after Seed belong to this one.
	// Seed takes over a second, so the margin cannot reach a previous Run.
	since := time.Now().Add(-500 * time.Millisecond)
	if err := workload.Run(ctx, client); err != nil {
		t.Fatal(err)
	}

	var fromProfile, fromLog shape.Grouper
	var pst, lst ingest.Stats
	if _, err := ingest.ReadProfile(ctx, client, []string{workload.DB}, &pst, fromProfile.Add); err != nil {
		t.Fatal(err)
	}
	f, err := ingest.OpenLog(env("MONGO_LOG", "../../deploy/logs/mongod.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	err = ingest.ReadLog(f, &lst, func(op ingest.Op) {
		if op.DB == workload.DB && !op.Time.Before(since) {
			fromLog.Add(op)
		}
	})
	if err != nil {
		t.Fatal(err)
	}

	want := map[string]int64{
		"advisor_test.orders aggregate {region:eq,status:eq} sort{total:-1}":          50, // E
		"advisor_test.orders aggregate {customerId:eq} count":                         50, // I_count
		"advisor_test.orders find {customerId:eq,status:eq}":                          50, // D
		"advisor_test.orders find {customerId:eq}":                                    50, // A
		"advisor_test.orders find {region:eq} sort{createdAt:1}":                      50, // C
		"advisor_test.orders find {status:eq,total:range} sort{createdAt:-1}":         50, // B
		"advisor_test.orders find {} or[{createdAt:range,region:eq}|{customerId:eq}]": 50, // P_or
		"advisor_test.users find {email:eq}":                                          50, // H
		"advisor_test.users find {username:eq}":                                       50, // H
		`advisor_test.users find {username:eq} collation{"locale":"en","strength":2}`: 50, // J_collation
		"advisor_test.events update {deviceId:eq}":                                    50, // K_update
		"advisor_test.events delete {deviceId:eq,kind:eq}":                            50, // L_delete
		"advisor_test.events findAndModify {deviceId:eq} sort{ts:-1}":                 50, // M_find_and_modify
		"advisor_test.events count {kind:eq}":                                         50, // N_count
		"advisor_test.events distinct {kind:eq} key{deviceId}":                        50, // O_distinct
	}
	for source, g := range map[string]*shape.Grouper{"profile": &fromProfile, "log": &fromLog} {
		got := map[string]int64{}
		for _, s := range g.Shapes() {
			got[s.Key] = s.Count
		}
		if len(got) != len(want) {
			t.Errorf("%s: %d shapes, want %d: %v", source, len(got), len(want), got)
		}
		for k, n := range want {
			if got[k] != n {
				t.Errorf("%s: %s count %d, want %d", source, k, got[k], n)
			}
		}
	}
}

func TestListIndexes(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	client, err := mongo.Connect(options.Client().ApplyURI(env("MONGO_URI", "mongodb://localhost:27017/?directConnection=true")))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Disconnect(context.Background()) }()
	if err := workload.Seed(ctx, client); err != nil {
		t.Fatal(err)
	}

	got, err := ingest.ListIndexes(ctx, client, workload.DB, "users")
	if err != nil {
		t.Fatal(err)
	}
	byKeys := map[string]ingest.Index{}
	for _, ix := range got {
		byKeys[ingest.KeysString(ix.Keys)] = ix
	}
	for _, k := range []string{"{ _id: 1 }", "{ email: 1 }", "{ email: 1, createdAt: 1 }",
		"{ username: 1 }", "{ username: 1, createdAt: 1 }", "{ legacyCode: 1 }"} {
		if _, ok := byKeys[k]; !ok {
			t.Errorf("missing index %s in %v", k, got)
		}
	}
	if !byKeys["{ username: 1 }"].Unique || byKeys["{ email: 1 }"].Unique {
		t.Errorf("unique flags wrong: %+v", got)
	}
}

// TestIndexStatsPerMember checks $indexStats is read from every member, and
// that a query served only by a secondary shows up as usage on that member.
func TestIndexStatsPerMember(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	uri := env("MONGO_URI", "mongodb://localhost:27017/?directConnection=true")
	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Disconnect(context.Background()) }()
	if err := workload.Seed(ctx, client); err != nil {
		t.Fatal(err)
	}

	legacy := func() ingest.IndexUsage {
		t.Helper()
		// Wait until every member has replicated the index.
		for range 50 {
			st, err := ingest.ReadIndexStats(ctx, uri, client, []string{workload.DB}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !st.Complete() || len(st.Members) != 3 {
				t.Fatalf("members: %+v", st.Members)
			}
			for _, u := range st.Indexes {
				if u.Coll == "users" && u.Name == "legacyCode_1" && len(u.Usage) == 3 {
					return u
				}
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Fatal("legacyCode_1 not on all 3 members")
		return ingest.IndexUsage{}
	}

	for _, m := range legacy().Usage {
		if m.Ops != 0 || m.Since.IsZero() {
			t.Errorf("before secondary read: %+v", m)
		}
	}

	const secondary = "localhost:27117"
	sc, err := mongo.Connect(options.Client().ApplyURI(uri).SetHosts([]string{secondary}).SetDirect(true))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sc.Disconnect(context.Background()) }()
	cur, err := sc.Database(workload.DB).Collection("users").Find(ctx,
		bson.D{{Key: "legacyCode", Value: "L00001"}}, options.Find().SetHint("legacyCode_1"))
	if err != nil {
		t.Fatal(err)
	}
	_ = cur.Close(ctx)

	for _, m := range legacy().Usage {
		want := int64(0)
		if m.Host == secondary {
			want = 1
		}
		if m.Ops != want {
			t.Errorf("after secondary read: %s ops %d, want %d", m.Host, m.Ops, want)
		}
	}
}
