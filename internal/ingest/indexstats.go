package ingest

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// ErrSharded is returned when the URI points at mongos.
var ErrSharded = errors.New("sharded clusters (mongos) are not supported")

// Member is one data-bearing node whose index usage must be read.
type Member struct {
	Host  string // empty for a standalone: use the given client
	State string // PRIMARY, SECONDARY, STANDALONE, or why it cannot be read
	Err   string // non-empty if its stats could not be read
}

// MemberUsage is one index's usage on one member.
type MemberUsage struct {
	Host  string
	Ops   int64     // accesses.ops: user operations since Since
	Since time.Time // accesses.since: when this node started counting
}

// IndexUsage is an index with its $indexStats from every member.
type IndexUsage struct {
	DB, Coll string
	Index
	Building bool
	Usage    []MemberUsage
}

// IndexStats is the index usage of a deployment.
type IndexStats struct {
	Members []Member
	Indexes []IndexUsage // sorted by DB, Coll, Name
}

// Complete reports whether every data-bearing member was read. Without that,
// no index may be called unused.
func (s IndexStats) Complete() bool {
	for _, m := range s.Members {
		if m.Err != "" {
			return false
		}
	}
	return len(s.Members) > 0
}

// Members lists the data-bearing members of the deployment client talks to:
// all replica set members except arbiters (hidden ones included), or the
// server itself when standalone. Members that are not PRIMARY or SECONDARY
// are returned with Err set.
func Members(ctx context.Context, client *mongo.Client) ([]Member, error) {
	admin := client.Database("admin")
	var hello struct {
		Msg     string `bson:"msg"`
		SetName string `bson:"setName"`
	}
	if err := admin.RunCommand(ctx, bson.D{{Key: "hello", Value: 1}}).Decode(&hello); err != nil {
		return nil, fmt.Errorf("hello: %w", err)
	}
	if hello.Msg == "isdbgrid" {
		return nil, ErrSharded
	}
	if hello.SetName == "" {
		return []Member{{State: "STANDALONE"}}, nil
	}
	// https://www.mongodb.com/docs/manual/reference/command/replSetGetStatus/
	var status struct {
		Members []struct {
			Name     string `bson:"name"`
			State    int    `bson:"state"`
			StateStr string `bson:"stateStr"`
		} `bson:"members"`
	}
	if err := admin.RunCommand(ctx, bson.D{{Key: "replSetGetStatus", Value: 1}}).Decode(&status); err != nil {
		return nil, fmt.Errorf("replSetGetStatus (needs the clusterMonitor role): %w", err)
	}
	var out []Member
	for _, m := range status.Members {
		const primary, secondary, arbiter = 1, 2, 7
		switch m.State {
		case arbiter:
			continue
		case primary, secondary:
			out = append(out, Member{Host: m.Name, State: m.StateStr})
		default:
			out = append(out, Member{Host: m.Name, State: m.StateStr, Err: "member is " + m.StateStr})
		}
	}
	return out, nil
}

// DialMember connects directly to one member, reusing uri's credentials and
// TLS settings. Members are dialed by the name the replica set config gives
// them; remap maps such a name to an address reachable from here (Docker and
// Kubernetes members often advertise internal hostnames).
func DialMember(uri, host string, remap map[string]string) (*mongo.Client, error) {
	addr := host
	if a, ok := remap[host]; ok {
		addr = a
	}
	return mongo.Connect(options.Client().ApplyURI(uri).SetHosts([]string{addr}).SetDirect(true).
		SetServerSelectionTimeout(10 * time.Second))
}

// Unreachable reports whether err means the server could not be reached.
func Unreachable(err error) bool {
	return mongo.IsNetworkError(err) || mongo.IsTimeout(err) || strings.Contains(err.Error(), "server selection error")
}

// MemberHint explains a member connection failure.
func MemberHint(host string, remap map[string]string, err error) string {
	if a, ok := remap[host]; ok {
		return fmt.Sprintf("%v (dialed %s via --member)", err, a)
	}
	return fmt.Sprintf("%v; if %s is a name only the cluster resolves (Docker, Kubernetes), map it with --member %s=<reachable host:port>", err, host, host)
}

// ReadIndexStats runs $indexStats on every collection of dbs (or of every user
// database) on every member. uri is reused for the per-member connections, so
// they keep its credentials and TLS settings. A member that fails is recorded
// in its Err; other errors are returned.
func ReadIndexStats(ctx context.Context, uri string, client *mongo.Client, dbs []string, remap map[string]string) (IndexStats, error) {
	members, err := Members(ctx, client)
	if err != nil {
		return IndexStats{}, err
	}
	colls, err := userCollections(ctx, client, dbs)
	if err != nil {
		return IndexStats{}, err
	}

	byKey := map[string]*IndexUsage{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := range members {
		if members[i].Err != "" {
			continue
		}
		wg.Add(1)
		go func(m *Member) {
			defer wg.Done()
			c := client
			if m.Host != "" {
				var err error
				if c, err = DialMember(uri, m.Host, remap); err != nil {
					m.Err = MemberHint(m.Host, remap, err)
					return
				}
				defer func() { _ = c.Disconnect(context.Background()) }()
				// Connecting is lazy: ping, so an unreachable member counts even
				// when there are no collections to read.
				if err := c.Ping(ctx, nil); err != nil {
					m.Err = MemberHint(m.Host, remap, err)
					return
				}
			}
			for _, ns := range colls {
				rows, err := indexStatsOf(ctx, c, ns[0], ns[1])
				if err != nil {
					if m.Host != "" && Unreachable(err) {
						m.Err = MemberHint(m.Host, remap, err)
					} else {
						m.Err = err.Error()
					}
					return
				}
				mu.Lock()
				for _, r := range rows {
					k := ns[0] + "." + ns[1] + "." + r.Name
					u, ok := byKey[k]
					if !ok {
						u = &IndexUsage{DB: ns[0], Coll: ns[1], Index: r.Spec.index()}
						byKey[k] = u
					}
					u.Building = u.Building || r.Building
					host := m.Host
					if host == "" {
						host = r.Host
					}
					u.Usage = append(u.Usage, MemberUsage{Host: host, Ops: r.Accesses.Ops, Since: r.Accesses.Since})
				}
				mu.Unlock()
			}
		}(&members[i])
	}
	wg.Wait()

	out := IndexStats{Members: members}
	for _, u := range byKey {
		sort.Slice(u.Usage, func(i, j int) bool { return u.Usage[i].Host < u.Usage[j].Host })
		out.Indexes = append(out.Indexes, *u)
	}
	sort.Slice(out.Indexes, func(i, j int) bool {
		a, b := out.Indexes[i], out.Indexes[j]
		return a.DB+"."+a.Coll+"."+a.Name < b.DB+"."+b.Coll+"."+b.Name
	})
	return out, nil
}

type indexStatsRow struct {
	Name     string `bson:"name"`
	Host     string `bson:"host"`
	Accesses struct {
		Ops   int64     `bson:"ops"`
		Since time.Time `bson:"since"`
	} `bson:"accesses"`
	Spec     indexSpec `bson:"spec"`
	Building bool      `bson:"building"`
}

// https://www.mongodb.com/docs/manual/reference/operator/aggregation/indexstats/
func indexStatsOf(ctx context.Context, c *mongo.Client, db, coll string) ([]indexStatsRow, error) {
	cur, err := c.Database(db).Collection(coll).Aggregate(ctx, mongo.Pipeline{{{Key: "$indexStats", Value: bson.D{}}}})
	if err != nil {
		return nil, fmt.Errorf("$indexStats on %s.%s: %w", db, coll, err)
	}
	var rows []indexStatsRow
	if err := cur.All(ctx, &rows); err != nil {
		return nil, fmt.Errorf("$indexStats on %s.%s: %w", db, coll, err)
	}
	return rows, nil
}

// userCollections lists [db, coll] pairs: regular collections only (no views,
// no system.*), in dbs or in every user database.
func userCollections(ctx context.Context, client *mongo.Client, dbs []string) ([][2]string, error) {
	if len(dbs) == 0 {
		names, err := client.ListDatabaseNames(ctx, bson.D{})
		if err != nil {
			return nil, fmt.Errorf("list databases: %w", err)
		}
		for _, n := range names {
			if _, _, ok := splitNS(n + ".x"); ok {
				dbs = append(dbs, n)
			}
		}
	}
	var out [][2]string
	for _, db := range dbs {
		names, err := client.Database(db).ListCollectionNames(ctx, bson.D{{Key: "type", Value: "collection"}})
		if err != nil {
			return nil, fmt.Errorf("list collections of %s: %w", db, err)
		}
		sort.Strings(names)
		for _, n := range names {
			if _, _, ok := splitNS(db + "." + n); ok {
				out = append(out, [2]string{db, n})
			}
		}
	}
	return out, nil
}
