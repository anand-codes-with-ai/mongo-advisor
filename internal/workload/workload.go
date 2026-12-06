// Package workload seeds a test database and runs a deliberately badly indexed
// workload against it. It is the fixture for integration tests and for the
// "apply recommended index, re-run, assert docsExamined drops" check.
//
// Every operation carries its scenario name as the command comment, so tests
// can find it in system.profile and the log. The advisor itself must never
// rely on comments.
package workload

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	DB          = "advisor_test"
	numOrders   = 200_000
	numUsers    = 20_000
	numCustomer = 10_000
	numEvents   = 50_000
	numDevices  = 5_000
	numKinds    = 50
	runsEach    = 50
	profileSize = 64 << 20 // default system.profile is 1MB; the workload overflows it
)

var (
	statuses = []string{"pending", "paid", "shipped", "delivered", "cancelled"}
	regions  = []string{"EU", "US", "APAC", "LATAM"}
	epoch    = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
)

// Scenario is one query pattern. Expect documents what the advisor should
// report for it; milestone 3/4 tests turn these into assertions.
type Scenario struct {
	Name   string
	Expect string
	run    func(ctx context.Context, db *mongo.Database, r *rand.Rand) error
}

// Scenarios lists the workload. Indexes that exist before it runs are created
// in Seed.
var Scenarios = []Scenario{
	{
		Name:   "A_missing_equality",
		Expect: "orders: COLLSCAN; create {customerId: 1}",
		run: func(ctx context.Context, db *mongo.Database, r *rand.Rand) error {
			return find(ctx, db.Collection("orders"), "A_missing_equality",
				bson.D{{Key: "customerId", Value: r.IntN(numCustomer)}}, nil, 0)
		},
	},
	{
		Name:   "B_esr",
		Expect: "orders: in-memory sort via {status: 1}; create {status: 1, createdAt: -1, total: 1}",
		run: func(ctx context.Context, db *mongo.Database, r *rand.Rand) error {
			return find(ctx, db.Collection("orders"), "B_esr",
				bson.D{{Key: "status", Value: pick(r, statuses)}, {Key: "total", Value: bson.D{{Key: "$gt", Value: 500 + r.IntN(400)}}}},
				bson.D{{Key: "createdAt", Value: -1}}, 50)
		},
	},
	{
		Name:   "C_sort_not_covered",
		Expect: "orders: in-memory sort via {region: 1}; create {region: 1, createdAt: 1}, then {region: 1} is a redundant prefix",
		run: func(ctx context.Context, db *mongo.Database, r *rand.Rand) error {
			return find(ctx, db.Collection("orders"), "C_sort_not_covered",
				bson.D{{Key: "region", Value: pick(r, regions)}}, bson.D{{Key: "createdAt", Value: 1}}, 20)
		},
	},
	{
		Name:   "D_low_selectivity_index",
		Expect: "orders: high keysExamined/nReturned via {status: 1}; create {customerId: 1, status: 1} (also covers A)",
		run: func(ctx context.Context, db *mongo.Database, r *rand.Rand) error {
			return find(ctx, db.Collection("orders"), "D_low_selectivity_index",
				bson.D{{Key: "status", Value: pick(r, statuses)}, {Key: "customerId", Value: r.IntN(numCustomer)}}, nil, 0)
		},
	},
	{
		Name:   "E_aggregate_match_sort",
		Expect: "orders: create {region: 1, status: 1, total: -1}",
		run: func(ctx context.Context, db *mongo.Database, r *rand.Rand) error {
			pipeline := mongo.Pipeline{
				{{Key: "$match", Value: bson.D{{Key: "region", Value: pick(r, regions)}, {Key: "status", Value: pick(r, statuses)}}}},
				{{Key: "$sort", Value: bson.D{{Key: "total", Value: -1}}}},
				{{Key: "$limit", Value: 10}},
			}
			cur, err := db.Collection("orders").Aggregate(ctx, pipeline, options.Aggregate().SetComment("E_aggregate_match_sort"))
			if err != nil {
				return err
			}
			return drain(ctx, cur)
		},
	},
	{
		Name:   "I_count",
		Expect: "orders: countDocuments COLLSCAN; served by A+D's {customerId: 1, status: 1} as a COUNT_SCAN (no documents read)",
		run: func(ctx context.Context, db *mongo.Database, r *rand.Rand) error {
			_, err := db.Collection("orders").CountDocuments(ctx, bson.D{{Key: "customerId", Value: r.IntN(numCustomer)}},
				options.Count().SetComment("I_count"))
			return err
		},
	},
	{
		Name:   "J_collation",
		Expect: "users: case-insensitive lookup; {username: 1} has the simple collation so cannot serve it; create {username: 1} with the query's collation",
		run: func(ctx context.Context, db *mongo.Database, r *rand.Rand) error {
			cur, err := db.Collection("users").Find(ctx, bson.D{{Key: "username", Value: fmt.Sprintf("USER%d", r.IntN(numUsers))}},
				options.Find().SetComment("J_collation").SetCollation(&options.Collation{Locale: "en", Strength: 2}))
			if err != nil {
				return err
			}
			return drain(ctx, cur)
		},
	},
	{
		Name:   "P_or",
		Expect: "orders: $or of customerId and region+createdAt range, COLLSCAN; each branch is served by an index already recommended (A+D's, C's): no extra index",
		run: func(ctx context.Context, db *mongo.Database, r *rand.Rand) error {
			return find(ctx, db.Collection("orders"), "P_or", bson.D{{Key: "$or", Value: bson.A{
				bson.D{{Key: "customerId", Value: r.IntN(numCustomer)}},
				bson.D{{Key: "region", Value: pick(r, regions)}, {Key: "createdAt", Value: bson.D{{Key: "$gt", Value: epoch.Add(360 * 24 * time.Hour)}}}},
			}}}, nil, 0)
		},
	},
	{
		Name:   "K_update",
		Expect: "events: updateMany by deviceId, COLLSCAN; served by {deviceId: 1, kind: 1} (from L)",
		run: func(ctx context.Context, db *mongo.Database, r *rand.Rand) error {
			_, err := db.Collection("events").UpdateMany(ctx, bson.D{{Key: "deviceId", Value: r.IntN(numDevices)}},
				bson.D{{Key: "$inc", Value: bson.D{{Key: "seen", Value: 1}}}}, options.UpdateMany().SetComment("K_update"))
			return err
		},
	},
	{
		Name:   "L_delete",
		Expect: "events: deleteMany by deviceId and kind, COLLSCAN; create {deviceId: 1, kind: 1}",
		run: func(ctx context.Context, db *mongo.Database, r *rand.Rand) error {
			n := r.IntN(numDevices)
			_, err := db.Collection("events").DeleteMany(ctx,
				bson.D{{Key: "deviceId", Value: n}, {Key: "kind", Value: kind(n)}}, options.DeleteMany().SetComment("L_delete"))
			return err
		},
	},
	{
		Name:   "M_find_and_modify",
		Expect: "events: findOneAndUpdate by deviceId, newest first, in-memory sort; create {deviceId: 1, ts: -1}",
		run: func(ctx context.Context, db *mongo.Database, r *rand.Rand) error {
			err := db.Collection("events").FindOneAndUpdate(ctx, bson.D{{Key: "deviceId", Value: r.IntN(numDevices)}},
				bson.D{{Key: "$set", Value: bson.D{{Key: "claimed", Value: true}}}},
				options.FindOneAndUpdate().SetSort(bson.D{{Key: "ts", Value: -1}}).SetComment("M_find_and_modify")).Err()
			if errors.Is(err, mongo.ErrNoDocuments) {
				return nil // L_delete removed them
			}
			return err
		},
	},
	{
		Name:   "N_count",
		Expect: "events: count command by kind, COLLSCAN; served by {kind: 1, deviceId: 1} (from O) as a COUNT_SCAN",
		run: func(ctx context.Context, db *mongo.Database, r *rand.Rand) error {
			return db.RunCommand(ctx, bson.D{{Key: "count", Value: "events"},
				{Key: "query", Value: bson.D{{Key: "kind", Value: kind(r.IntN(numKinds))}}}, {Key: "comment", Value: "N_count"}}).Err()
		},
	},
	{
		Name:   "O_distinct",
		Expect: "events: distinct deviceId by kind, COLLSCAN; create {kind: 1, deviceId: 1} (distinct key last: no document reads)",
		run: func(ctx context.Context, db *mongo.Database, r *rand.Rand) error {
			return db.Collection("events").Distinct(ctx, "deviceId", bson.D{{Key: "kind", Value: kind(r.IntN(numKinds))}},
				options.Distinct().SetComment("O_distinct")).Err()
		},
	},
	{
		Name:   "H_well_indexed",
		Expect: "users: no recommendation (negative control)",
		run: func(ctx context.Context, db *mongo.Database, r *rand.Rand) error {
			users := db.Collection("users")
			n := r.IntN(numUsers)
			if err := find(ctx, users, "H_well_indexed", bson.D{{Key: "email", Value: fmt.Sprintf("user%d@example.com", n)}}, nil, 0); err != nil {
				return err
			}
			return find(ctx, users, "H_well_indexed", bson.D{{Key: "username", Value: fmt.Sprintf("user%d", n)}}, nil, 0)
		},
	},
}

// Index scenarios with no queries of their own (F, F', G) live in Seed:
//   F  users {email: 1} is a prefix of {email: 1, createdAt: 1}: drop as redundant.
//   F' users unique {username: 1} prefixes {username: 1, createdAt: 1}: must NOT be
//      flagged redundant, because dropping it loses the unique constraint.
//   G  users {legacyCode: 1} is never queried: unused.

// Seed drops and recreates DB with deterministic data and the starting
// indexes, then turns profiling on for DB with a larger system.profile.
// Profiling stays off while loading so system.profile holds only the workload.
func Seed(ctx context.Context, client *mongo.Client) error {
	db := client.Database(DB)
	if err := db.Drop(ctx); err != nil {
		return fmt.Errorf("drop %s: %w", DB, err)
	}
	if err := profile(ctx, db, 0); err != nil {
		return err
	}
	if err := db.CreateCollection(ctx, "system.profile",
		options.CreateCollection().SetCapped(true).SetSizeInBytes(profileSize)); err != nil {
		return fmt.Errorf("create system.profile: %w", err)
	}

	r := rand.New(rand.NewPCG(42, 42))
	if err := insert(ctx, db.Collection("orders"), numOrders, func(i int) bson.D {
		return bson.D{
			{Key: "customerId", Value: r.IntN(numCustomer)},
			{Key: "status", Value: pick(r, statuses)},
			{Key: "region", Value: pick(r, regions)},
			{Key: "createdAt", Value: epoch.Add(time.Duration(r.IntN(365*24)) * time.Hour)},
			{Key: "total", Value: 1 + r.Float64()*999},
		}
	}); err != nil {
		return err
	}
	if err := insert(ctx, db.Collection("users"), numUsers, func(i int) bson.D {
		return bson.D{
			{Key: "email", Value: fmt.Sprintf("user%d@example.com", i)},
			{Key: "username", Value: fmt.Sprintf("user%d", i)},
			{Key: "createdAt", Value: epoch.Add(time.Duration(i) * time.Minute)},
			{Key: "legacyCode", Value: fmt.Sprintf("L%05d", i)},
		}
	}); err != nil {
		return err
	}

	if err := insert(ctx, db.Collection("events"), numEvents, func(i int) bson.D {
		return bson.D{
			{Key: "deviceId", Value: i % numDevices},
			{Key: "kind", Value: kind(i)},
			{Key: "ts", Value: epoch.Add(time.Duration(i) * time.Second)},
		}
	}); err != nil {
		return err
	}

	if _, err := db.Collection("orders").Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "region", Value: 1}}},
		{Keys: bson.D{{Key: "status", Value: 1}}},
	}); err != nil {
		return fmt.Errorf("orders indexes: %w", err)
	}
	if _, err := db.Collection("users").Indexes().CreateMany(ctx, []mongo.IndexModel{
		{Keys: bson.D{{Key: "email", Value: 1}}},
		{Keys: bson.D{{Key: "email", Value: 1}, {Key: "createdAt", Value: 1}}},
		{Keys: bson.D{{Key: "username", Value: 1}}, Options: options.Index().SetUnique(true)},
		{Keys: bson.D{{Key: "username", Value: 1}, {Key: "createdAt", Value: 1}}},
		{Keys: bson.D{{Key: "legacyCode", Value: 1}}},
	}); err != nil {
		return fmt.Errorf("users indexes: %w", err)
	}
	return profile(ctx, db, 1)
}

// Run executes every scenario runsEach times with deterministic parameters.
func Run(ctx context.Context, client *mongo.Client) error {
	db := client.Database(DB)
	r := rand.New(rand.NewPCG(7, 7))
	for _, s := range Scenarios {
		for range runsEach {
			if err := s.run(ctx, db, r); err != nil {
				return fmt.Errorf("scenario %s: %w", s.Name, err)
			}
		}
	}
	return nil
}

// ResetProfile empties DB's system.profile and turns profiling back on, so a
// second Run (for example after applying indexes) is measured on its own.
func ResetProfile(ctx context.Context, client *mongo.Client) error {
	db := client.Database(DB)
	if err := profile(ctx, db, 0); err != nil {
		return err
	}
	if err := db.Collection("system.profile").Drop(ctx); err != nil {
		return fmt.Errorf("drop system.profile: %w", err)
	}
	if err := db.CreateCollection(ctx, "system.profile",
		options.CreateCollection().SetCapped(true).SetSizeInBytes(profileSize)); err != nil {
		return fmt.Errorf("create system.profile: %w", err)
	}
	return profile(ctx, db, 1)
}

func profile(ctx context.Context, db *mongo.Database, level int) error {
	cmd := bson.D{{Key: "profile", Value: level}}
	if level > 0 {
		cmd = append(cmd, bson.E{Key: "slowms", Value: 0})
	}
	if err := db.RunCommand(ctx, cmd).Err(); err != nil {
		return fmt.Errorf("profile %d: %w", level, err)
	}
	return nil
}

func insert(ctx context.Context, coll *mongo.Collection, n int, doc func(i int) bson.D) error {
	const batch = 10_000
	docs := make([]bson.D, 0, batch)
	for i := range n {
		docs = append(docs, doc(i))
		if len(docs) == batch || i == n-1 {
			if _, err := coll.InsertMany(ctx, docs); err != nil {
				return fmt.Errorf("insert %s: %w", coll.Name(), err)
			}
			docs = docs[:0]
		}
	}
	return nil
}

func find(ctx context.Context, coll *mongo.Collection, comment string, filter, sort bson.D, limit int64) error {
	opts := options.Find().SetComment(comment)
	if sort != nil {
		opts.SetSort(sort)
	}
	if limit > 0 {
		opts.SetLimit(limit)
	}
	cur, err := coll.Find(ctx, filter, opts)
	if err != nil {
		return err
	}
	return drain(ctx, cur)
}

func drain(ctx context.Context, cur *mongo.Cursor) error {
	defer func() { _ = cur.Close(ctx) }()
	for cur.Next(ctx) {
	}
	return cur.Err()
}

func kind(i int) string { return fmt.Sprintf("k%d", i%numKinds) }

func pick(r *rand.Rand, s []string) string { return s[r.IntN(len(s))] }
