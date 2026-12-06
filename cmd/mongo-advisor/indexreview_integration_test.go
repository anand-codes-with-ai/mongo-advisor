//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/anand-codes-with-ai/mongo-advisor/internal/analyze"
	"github.com/anand-codes-with-ai/mongo-advisor/internal/report"
	"github.com/anand-codes-with-ai/mongo-advisor/internal/workload"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// TestIndexReview checks redundant and unused detection on the workload's
// deliberately bad indexes, across all replica set members.
func TestIndexReview(t *testing.T) {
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

	noWindow := analyze.Options{MinWaste: 100, MinWindow: 0}
	// review waits until every member has the seeded indexes, then returns
	// the findings as "coll.index -> category".
	review := func(opts analyze.Options) map[string]string {
		t.Helper()
		var got map[string]string
		for range 50 {
			in, err := collect(source{uri: uri, dbs: []string{workload.DB}}, opts)
			if err != nil {
				t.Fatal(err)
			}
			f := in.Indexes
			if f == nil || !f.Complete || len(f.Members) != 3 {
				t.Fatalf("index review: %+v (%s)", f, in.IndexReviewNote)
			}
			got = map[string]string{}
			for _, r := range f.Redundant {
				got[r.Coll+"."+r.Index.Name] = "redundant:" + r.CoveredBy.Name
				if r.ByRecommendation > 0 {
					got[r.Coll+"."+r.Index.Name] = "redundant-after-recommendation"
				}
			}
			for _, u := range f.Unused {
				got[u.Coll+"."+u.Index.Name] += "|unused"
			}
			for _, u := range f.NotEnoughData {
				got[u.Coll+"."+u.Index.Name] += "|not-enough-data"
			}
			if _, ok := got["users.legacyCode_1"]; ok {
				return got
			}
			time.Sleep(200 * time.Millisecond) // index not yet on every member
		}
		return got
	}

	got := review(noWindow)
	t.Logf("findings: %v", got)

	// The JSON output carries the same review.
	in, err := collect(source{uri: uri, dbs: []string{workload.DB}}, noWindow)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := report.JSON(&buf, in); err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		IndexReview struct {
			Complete bool              `json:"complete"`
			Members  []json.RawMessage `json:"members"`
		} `json:"index_review"`
	}
	if err := json.Unmarshal(buf.Bytes(), &parsed); err != nil || !parsed.IndexReview.Complete || len(parsed.IndexReview.Members) != 3 {
		t.Errorf("JSON index review: %+v, err %v", parsed, err)
	}

	// F: which of email_1 / email_1_createdAt_1 the planner uses is not
	// deterministic. Either email_1 is redundant (the compound is used), or
	// email_1 is kept and the compound is unused. Never drop both.
	switch {
	case got["users.email_1"] == "redundant:email_1_createdAt_1":
	case got["users.email_1"] == "" && got["users.email_1_createdAt_1"] == "|unused":
	default:
		t.Errorf("email indexes: email_1 %q, email_1_createdAt_1 %q", got["users.email_1"], got["users.email_1_createdAt_1"])
	}
	expect := map[string]string{
		"orders.region_1":    "redundant-after-recommendation",
		"orders.status_1":    "redundant-after-recommendation",
		"users.legacyCode_1": "|unused", // G
	}
	for k, v := range expect {
		if got[k] != v && got[k] != v+"|unused" {
			t.Errorf("%s: got %q, want %q", k, got[k], v)
		}
	}
	if v, ok := got["users.username_1"]; ok && v != "|unused" {
		t.Errorf("unique username_1 must not be redundant: %q", v) // F'
	}
	if v := got["users.username_1"]; v == "|unused" {
		t.Error("unique username_1 must be kept, not unused")
	}

	if got := review(analyze.DefaultOptions)["users.legacyCode_1"]; got != "|not-enough-data" {
		t.Errorf("with a 7-day window, legacyCode_1 = %q, want not-enough-data", got)
	}

	// One read on a secondary makes the index used: it must no longer be unused.
	sc, err := mongo.Connect(options.Client().ApplyURI(uri).SetHosts([]string{"localhost:27117"}).SetDirect(true))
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
	in, err = collect(source{uri: uri, dbs: []string{workload.DB}}, noWindow)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range in.Indexes.Unused {
		if u.Index.Name == "legacyCode_1" {
			t.Error("legacyCode_1 still unused after a read on a secondary")
		}
	}
}
