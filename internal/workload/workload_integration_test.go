//go:build integration

package workload

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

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

// TestWorkloadIsCaptured checks the fixture itself: every scenario reaches
// system.profile and the logv2 file, and the bad scenarios really are bad.
func TestWorkloadIsCaptured(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	client, err := mongo.Connect(options.Client().ApplyURI(env("MONGO_URI", "mongodb://localhost:27017/?directConnection=true")))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Disconnect(context.Background()) }()

	if err := Seed(ctx, client); err != nil {
		t.Fatal(err)
	}
	if err := Run(ctx, client); err != nil {
		t.Fatal(err)
	}

	prof := client.Database(DB).Collection("system.profile")
	for _, s := range Scenarios {
		n, err := prof.CountDocuments(ctx, bson.D{{Key: "command.comment", Value: s.Name}})
		if err != nil {
			t.Fatal(err)
		}
		if n < runsEach {
			t.Errorf("%s: %d profile entries, want >= %d", s.Name, n, runsEach)
		}
	}

	// Field names per https://www.mongodb.com/docs/manual/reference/database-profiler/
	bad := []struct {
		scenario string
		filter   bson.D
	}{
		{"A_missing_equality", bson.D{{Key: "planSummary", Value: bson.D{{Key: "$ne", Value: "COLLSCAN"}}}}},
		{"B_esr", bson.D{{Key: "hasSortStage", Value: bson.D{{Key: "$ne", Value: true}}}}},
		{"C_sort_not_covered", bson.D{{Key: "hasSortStage", Value: bson.D{{Key: "$ne", Value: true}}}}},
	}
	for _, b := range bad {
		f := append(bson.D{{Key: "command.comment", Value: b.scenario}}, b.filter...)
		if n, err := prof.CountDocuments(ctx, f); err != nil {
			t.Fatal(err)
		} else if n > 0 {
			t.Errorf("%s: %d entries not showing the intended problem (%v)", b.scenario, n, b.filter)
		}
	}

	logPath := env("MONGO_LOG", "../../deploy/logs/mongod.log")
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read mongod log: %v", err)
	}
	for _, s := range Scenarios {
		if !strings.Contains(string(data), `"comment":"`+s.Name+`"`) {
			t.Errorf("%s: not found in %s", s.Name, logPath)
		}
	}
}
