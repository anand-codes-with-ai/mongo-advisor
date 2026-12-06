//go:build integration

package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/anand-codes-with-ai/mongo-advisor/internal/analyze"
	"github.com/anand-codes-with-ai/mongo-advisor/internal/workload"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func replicaSetURI() string {
	if uri := os.Getenv("MONGO_URI"); uri != "" {
		return uri
	}
	return "mongodb://localhost:27017/?directConnection=true"
}

// runCLI runs the command and returns its exit code and output.
func runCLI(args ...string) (int, string) {
	var out strings.Builder
	code := run(args, &out, &out)
	return code, out.String()
}

// TestDoctorReplicaSet checks every member and its log path, and --member.
func TestDoctorReplicaSet(t *testing.T) {
	uri := replicaSetURI()
	code, out := runCLI("doctor", "--uri", uri)
	for _, want := range []string{
		"replica set, 3 data-bearing members",
		"member localhost:27117 SECONDARY: reachable",
		"log on localhost:27017: /var/log/mongodb/mongod.log",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("doctor output lacks %q:\n%s", want, out)
		}
	}
	if code != 0 {
		t.Errorf("doctor exit %d, want 0:\n%s", code, out)
	}

	// A member mapped to an address that refuses: a problem, named as mapped.
	code, out = runCLI("doctor", "--uri", uri, "--member", "localhost:27217=127.0.0.1:1")
	if code != 1 || !strings.Contains(out, "dialed 127.0.0.1:1 via --member") {
		t.Errorf("bad --member: exit %d\n%s", code, out)
	}
}

// TestScanMemberRemap reviews index usage with members reached through
// --member addresses.
func TestScanMemberRemap(t *testing.T) {
	src := source{uri: replicaSetURI(), dbs: []string{workload.DB},
		remap: map[string]string{"localhost:27117": "127.0.0.1:27117", "localhost:27217": "127.0.0.1:27217"}}
	in, err := collect(src, analyze.DefaultOptions)
	if err != nil {
		t.Fatal(err)
	}
	if in.Indexes == nil || !in.Indexes.Complete {
		t.Fatalf("index review not complete: %+v %s", in.Indexes, in.IndexReviewNote)
	}

	src.remap = map[string]string{"localhost:27217": "127.0.0.1:1"}
	if in, err = collect(src, analyze.DefaultOptions); err != nil {
		t.Fatal(err)
	}
	if in.Indexes == nil || in.Indexes.Complete || len(in.Indexes.Unused) != 0 {
		t.Errorf("unreachable member: review must be incomplete with nothing unused: %+v", in.Indexes)
	}
}

// TestAuth runs doctor and scan as users with too few and with enough
// privileges on an auth-enabled mongod (MONGO_AUTH_URI, a root user).
func TestAuth(t *testing.T) {
	rootURI := os.Getenv("MONGO_AUTH_URI")
	if rootURI == "" {
		t.Skip("MONGO_AUTH_URI not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	root, err := mongo.Connect(options.Client().ApplyURI(rootURI))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Disconnect(context.Background()) }()

	const dbName = "advisor_auth"
	db := root.Database(dbName)
	if err := db.Drop(ctx); err != nil {
		t.Fatal(err)
	}
	docs := make([]any, 2000)
	for i := range docs {
		docs[i] = bson.D{{Key: "k", Value: i}}
	}
	if _, err := db.Collection("c").InsertMany(ctx, docs); err != nil {
		t.Fatal(err)
	}
	must := func(cmd bson.D) {
		t.Helper()
		if err := db.RunCommand(ctx, cmd).Err(); err != nil {
			t.Fatal(err)
		}
	}
	must(bson.D{{Key: "profile", Value: 1}, {Key: "slowms", Value: 0}})
	for i := range 5 {
		if err := db.Collection("c").FindOne(ctx, bson.D{{Key: "k", Value: 1999 - i}}).Err(); err != nil { // reads the whole collection
			t.Fatal(err)
		}
	}
	readRole := bson.D{{Key: "role", Value: "read"}, {Key: "db", Value: dbName}}
	monitor := bson.D{{Key: "role", Value: "clusterMonitor"}, {Key: "db", Value: "admin"}}
	for user, roles := range map[string]bson.A{"ro": {readRole}, "mon": {readRole, monitor}} {
		_ = db.RunCommand(ctx, bson.D{{Key: "dropUser", Value: user}}).Err()
		must(bson.D{{Key: "createUser", Value: user}, {Key: "pwd", Value: user + "pw"}, {Key: "roles", Value: roles}})
	}
	// The users live in advisor_auth; the host part comes from MONGO_AUTH_URI.
	_, hostPart, _ := strings.Cut(rootURI, "@")
	hostPart, _, _ = strings.Cut(hostPart, "/")
	uriFor := func(user string) string {
		return "mongodb://" + user + ":" + user + "pw@" + hostPart + "/?authSource=" + dbName
	}

	// read only: no $indexStats, no profiler. doctor says so and how to fix it.
	code, out := runCLI("doctor", "--uri", uriFor("ro"), "--db", dbName)
	if code != 1 || !strings.Contains(out, "$indexStats on advisor_auth.c: Unauthorized") ||
		!strings.Contains(out, `roles: ["clusterMonitor", "readAnyDatabase"]`) || strings.Contains(out, "ropw") {
		t.Errorf("doctor as ro: exit %d\n%s", code, out)
	}
	code, out = runCLI("scan", "--uri", uriFor("ro"), "--db", dbName)
	if code != 1 || !strings.Contains(out, "Unauthorized") || strings.Contains(out, "ropw") {
		t.Errorf("scan as ro: exit %d\n%s", code, out)
	}

	// clusterMonitor: everything works, and the slow query is found.
	code, out = runCLI("doctor", "--uri", uriFor("mon"), "--db", dbName)
	if code != 0 || !strings.Contains(out, "profiler on advisor_auth: level 1") {
		t.Errorf("doctor as mon: exit %d\n%s", code, out)
	}
	code, out = runCLI("scan", "--uri", uriFor("mon"), "--db", dbName)
	if code != 0 || !strings.Contains(out, "advisor_auth.c find {k:eq}") {
		t.Errorf("scan as mon: exit %d\n%s", code, out)
	}
}
