package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/anand-codes-with-ai/mongo-advisor/internal/ingest"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// rolesFix is the least-privilege user scan needs (README "Permissions").
const rolesFix = `db.getSiblingDB("admin").createUser({ user: "advisor", pwd: passwordPrompt(),
        roles: ["clusterMonitor", "readAnyDatabase"] })`

// short trims a server error to its code name and message, without the
// echoed command document.
func short(err error) string {
	var ce mongo.CommandError
	if errors.As(err, &ce) {
		msg, _, _ := strings.Cut(ce.Message, " to execute command")
		return ce.Name + ": " + msg
	}
	return err.Error()
}

// checker prints one line per check and counts problems.
type checker struct {
	w            io.Writer
	fails, warns int
}

func (c *checker) ok(format string, a ...any) { fmt.Fprintf(c.w, "ok    "+format+"\n", a...) }
func (c *checker) warn(format string, a ...any) {
	c.warns++
	fmt.Fprintf(c.w, "WARN  "+format+"\n", a...)
}
func (c *checker) fail(format string, a ...any) {
	c.fails++
	fmt.Fprintf(c.w, "FAIL  "+format+"\n", a...)
}

// doctor checks that scan can run against a deployment and says how to fix
// what is missing. It changes nothing. Exit 1 if a check failed.
func doctor(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var dbs list
	remap := hostMap{}
	uri := fs.String("uri", "", "MongoDB connection URI (default: $MONGODB_URI)")
	fs.Var(&dbs, "db", "database to check the profiler of (repeatable; default: every user database)")
	fs.Var(remap, "member", "HOST=ADDR: dial replica set member HOST (as the set names it) at ADDR (repeatable)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *uri == "" {
		*uri = os.Getenv("MONGODB_URI")
	}
	if *uri == "" || fs.NArg() > 0 {
		fmt.Fprintln(stderr, "doctor needs --uri (or $MONGODB_URI) and no other arguments")
		return 2
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c := &checker{w: stdout}
	client, err := mongo.Connect(options.Client().ApplyURI(*uri).SetServerSelectionTimeout(10 * time.Second))
	if err == nil {
		defer func() { _ = client.Disconnect(context.Background()) }()
		err = client.Ping(ctx, nil)
	}
	if err != nil {
		c.fail("connect: %s%s", redact(err.Error(), *uri), connectHint(err))
		return c.done()
	}
	checkDeployment(ctx, c, *uri, client, remap)
	checkProfilers(ctx, c, client, dbs)
	return c.done()
}

func (c *checker) done() int {
	fmt.Fprintf(c.w, "\n%d problems, %d warnings\n", c.fails, c.warns)
	if c.fails > 0 {
		return 1
	}
	return 0
}

// checkDeployment checks the server, every member, index stats and logs.
func checkDeployment(ctx context.Context, c *checker, uri string, client *mongo.Client, remap map[string]string) {
	admin := client.Database("admin")
	var build struct {
		Version string `bson:"version"`
	}
	_ = admin.RunCommand(ctx, bson.D{{Key: "buildInfo", Value: 1}}).Decode(&build)
	members, err := ingest.Members(ctx, client)
	switch {
	case errors.Is(err, ingest.ErrSharded):
		c.fail("topology: mongos. Sharded clusters are not supported; point --uri at a replica set (shard) instead")
		return
	case err != nil:
		c.fail("topology: %s. Fix: a user with clusterMonitor, e.g.\n      %s", short(err), rolesFix)
		return
	}
	topo := "standalone"
	if members[0].Host != "" {
		topo = fmt.Sprintf("replica set, %d data-bearing members", len(members))
	}
	if major, _ := strconv.Atoi(strings.Split(build.Version, ".")[0]); major < 6 {
		c.warn("server: MongoDB %s, %s. mongo-advisor is tested on 6.0+", build.Version, topo)
	} else {
		c.ok("server: MongoDB %s, %s", build.Version, topo)
	}

	for _, m := range members {
		name, mc := m.Host, client
		if name == "" {
			name = "standalone"
		} else {
			if m.Err != "" {
				c.fail("member %s: %s. Its index usage cannot be read, so nothing will be called unused", name, m.Err)
				continue
			}
			mc, err = ingest.DialMember(uri, m.Host, remap)
			if err == nil {
				defer func(mc *mongo.Client) { _ = mc.Disconnect(context.Background()) }(mc)
				err = mc.Ping(ctx, nil)
			}
			if err != nil {
				c.fail("member %s: %s", name, redact(ingest.MemberHint(m.Host, remap, err), uri))
				continue
			}
		}
		if m.Host == "" {
			c.ok("standalone: reachable")
		} else {
			c.ok("member %s %s: reachable", name, m.State)
		}
		checkLog(ctx, c, name, mc)
	}
	checkIndexStats(ctx, c, client)
}

// checkLog tells where the member's log is, for scan --log.
// https://www.mongodb.com/docs/manual/reference/command/getCmdLineOpts/
func checkLog(ctx context.Context, c *checker, name string, mc *mongo.Client) {
	var opts struct {
		Parsed struct {
			SystemLog struct {
				Destination string `bson:"destination"`
				Path        string `bson:"path"`
			} `bson:"systemLog"`
		} `bson:"parsed"`
	}
	if err := mc.Database("admin").RunCommand(ctx, bson.D{{Key: "getCmdLineOpts", Value: 1}}).Decode(&opts); err != nil {
		c.warn("log on %s: cannot tell where it is (%s)", name, short(err))
		return
	}
	switch l := opts.Parsed.SystemLog; l.Destination {
	case "file":
		c.ok("log on %s: %s. On that host: mongo-advisor scan --log %s", name, l.Path, l.Path)
	case "syslog":
		c.ok("log on %s: syslog. Analyze the profiler instead, or export the mongod messages to a file", name)
	default:
		c.ok("log on %s: stdout. For a container: docker logs <container> 2>&1 | mongo-advisor scan --log -", name)
	}
}

// checkIndexStats runs $indexStats on one user collection, if any.
func checkIndexStats(ctx context.Context, c *checker, client *mongo.Client) {
	names, err := client.ListDatabaseNames(ctx, bson.D{})
	if err != nil {
		c.fail("listDatabases: %s. Fix: a user with readAnyDatabase, e.g.\n      %s", short(err), rolesFix)
		return
	}
	for _, db := range names {
		if db == "admin" || db == "config" || db == "local" {
			continue
		}
		colls, err := client.Database(db).ListCollectionNames(ctx, bson.D{{Key: "type", Value: "collection"}})
		if err != nil {
			c.fail("listCollections on %s: %s. Fix: a user with readAnyDatabase, e.g.\n      %s", db, short(err), rolesFix)
			return
		}
		for _, coll := range colls {
			if strings.HasPrefix(coll, "system.") {
				continue
			}
			cur, err := client.Database(db).Collection(coll).Aggregate(ctx, mongo.Pipeline{{{Key: "$indexStats", Value: bson.D{}}}})
			if err != nil {
				c.fail("$indexStats on %s.%s: %s. Fix: a user with clusterMonitor, e.g.\n      %s", db, coll, short(err), rolesFix)
				return
			}
			_ = cur.Close(ctx)
			c.ok("permissions: listDatabases, listCollections and $indexStats work")
			return
		}
	}
	c.warn("no user collection found to check $indexStats on")
}

// checkProfilers reports each database's profiler: scan --uri reads it.
func checkProfilers(ctx context.Context, c *checker, client *mongo.Client, dbs []string) {
	if len(dbs) == 0 {
		names, err := client.ListDatabaseNames(ctx, bson.D{})
		if err != nil {
			return // reported by checkIndexStats
		}
		for _, n := range names {
			if n != "admin" && n != "config" && n != "local" {
				dbs = append(dbs, n)
			}
		}
	}
	on := 0
	for _, name := range dbs {
		db := client.Database(name)
		var level struct {
			Was    int `bson:"was"`
			SlowMS int `bson:"slowms"`
		}
		if err := db.RunCommand(ctx, bson.D{{Key: "profile", Value: -1}}).Decode(&level); err != nil {
			c.warn("profiler on %s: level unknown (%s). clusterMonitor can read it", name, short(err))
			continue
		}
		if level.Was == 0 {
			c.warn("profiler on %s: off. To analyze it live: db.getSiblingDB(%q).setProfilingLevel(1, { slowms: 100 }); or scan the log", name, name)
			continue
		}
		n, err := db.Collection("system.profile").EstimatedDocumentCount(ctx)
		if err != nil {
			c.fail("profiler on %s: system.profile not readable (%s). Fix: a user with clusterMonitor, e.g.\n      %s", name, short(err), rolesFix)
			continue
		}
		on++
		c.ok("profiler on %s: level %d, slowms %d, %d entries on this node", name, level.Was, level.SlowMS, n)
	}
	if on == 0 {
		c.warn("no database is known to be profiled: scan --uri alone will find no queries. Scan the log instead (scan --log ... --uri ...)")
	}
}
