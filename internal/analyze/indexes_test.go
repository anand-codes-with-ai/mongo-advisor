package analyze

import (
	"slices"
	"testing"
	"time"

	"github.com/anand-codes-with-ai/mongo-advisor/internal/ingest"
)

var now = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

// usage builds an IndexUsage on db.c seen by members a and b, observed for
// days, with the given ops per member.
func usage(t *testing.T, name, keyStr string, days int, ops ...int64) ingest.IndexUsage {
	t.Helper()
	u := ingest.IndexUsage{DB: "db", Coll: "c", Index: ingest.Index{Name: name, Keys: keys(t, keyStr)}}
	for i, n := range ops {
		u.Usage = append(u.Usage, ingest.MemberUsage{
			Host: string(rune('a' + i)), Ops: n, Since: now.Add(-time.Duration(days) * 24 * time.Hour),
		})
	}
	return u
}

func twoMembers(ixs ...ingest.IndexUsage) ingest.IndexStats {
	return ingest.IndexStats{Members: []ingest.Member{{Host: "a"}, {Host: "b"}}, Indexes: ixs}
}

func names[T any](items []T, name func(T) string) []string {
	var out []string
	for _, it := range items {
		out = append(out, name(it))
	}
	return out
}

func TestReviewIndexes(t *testing.T) {
	unique := usage(t, "u_1", "u: 1", 30, 0, 0)
	unique.Unique = true
	ttl := usage(t, "t_1", "t: 1", 30, 0, 0)
	ttl.TTL = true
	building := usage(t, "bld_1", "bld: 1", 30, 0, 0)
	building.Building = true

	stats := twoMembers(
		usage(t, "_id_", "_id: 1", 30, 0, 0),
		usage(t, "a_1", "a: 1", 30, 5, 0),             // used, but a prefix of a_1_b_-1
		usage(t, "a_1_b_-1", "a: 1, b: -1", 30, 9, 9), // used
		usage(t, "idle_1", "idle: 1", 30, 0, 0),       // unused for 30 days
		usage(t, "recent_1", "recent: 1", 2, 0, 0),    // no use, but only 2 days of data
		usage(t, "secondary_1", "secondary: 1", 30, 0, 3),
		usage(t, "lagging_1", "lagging: 1", 30, 0), // only on one member
		unique, ttl, building,
	)
	f := ReviewIndexes(stats, nil, now, DefaultOptions)

	if !f.Complete {
		t.Fatal("want complete")
	}
	if got := names(f.Redundant, func(r RedundantIndex) string { return r.Index.Name + "<" + r.CoveredBy.Name }); !slices.Equal(got, []string{"a_1<a_1_b_-1"}) {
		t.Errorf("redundant %q", got)
	}
	if got := names(f.Unused, func(i IdleIndex) string { return i.Index.Name }); !slices.Equal(got, []string{"idle_1"}) {
		t.Errorf("unused %q", got)
	}
	if got := names(f.NotEnoughData, func(i IdleIndex) string { return i.Index.Name }); !slices.Equal(got, []string{"recent_1"}) {
		t.Errorf("not enough data %q", got)
	}
	if got := names(f.Kept, func(k KeptIndex) string { return k.Index.Name }); !slices.Equal(got, []string{"u_1", "t_1"}) {
		t.Errorf("kept %q", got)
	}
	if f.Unused[0].Window != 30*24*time.Hour {
		t.Errorf("window %s", f.Unused[0].Window)
	}
}

func TestReviewIndexesIncomplete(t *testing.T) {
	stats := twoMembers(usage(t, "idle_1", "idle: 1", 30, 0, 0), usage(t, "x_1", "x: 1", 30, 0, 0), usage(t, "x_1_y_1", "x: 1, y: 1", 30, 1, 1))
	stats.Members[1].Err = "connection refused"
	f := ReviewIndexes(stats, nil, now, DefaultOptions)
	if f.Complete || len(f.Unused)+len(f.NotEnoughData)+len(f.Kept) != 0 {
		t.Errorf("incomplete stats must not report unused indexes: %+v", f)
	}
	if len(f.Redundant) != 1 {
		t.Errorf("redundancy does not need usage stats: %+v", f.Redundant)
	}
}

func TestRedundantRules(t *testing.T) {
	tests := []struct {
		name  string
		a, b  ingest.IndexUsage
		setup func(a, b *ingest.IndexUsage)
		want  bool
	}{
		{"prefix", usage(t, "a", "x: 1", 1), usage(t, "b", "x: 1, y: 1", 1), nil, true},
		{"reversed prefix", usage(t, "a", "x: -1, y: 1", 1), usage(t, "b", "x: 1, y: -1, z: 1", 1), nil, true},
		{"mixed directions", usage(t, "a", "x: 1, y: 1", 1), usage(t, "b", "x: 1, y: -1, z: 1", 1), nil, false},
		{"not a prefix", usage(t, "a", "y: 1", 1), usage(t, "b", "x: 1, y: 1", 1), nil, false},
		{"same keys", usage(t, "a", "x: 1", 1), usage(t, "b", "x: 1", 1), nil, false},
		{"unique kept", usage(t, "a", "x: 1", 1), usage(t, "b", "x: 1, y: 1", 1), func(a, _ *ingest.IndexUsage) { a.Unique = true }, false},
		{"partial kept", usage(t, "a", "x: 1", 1), usage(t, "b", "x: 1, y: 1", 1), func(a, _ *ingest.IndexUsage) { a.Partial = true }, false},
		{"hidden cover", usage(t, "a", "x: 1", 1), usage(t, "b", "x: 1, y: 1", 1), func(_, b *ingest.IndexUsage) { b.Hidden = true }, false},
		{"partial cover", usage(t, "a", "x: 1", 1), usage(t, "b", "x: 1, y: 1", 1), func(_, b *ingest.IndexUsage) { b.Partial = true }, false},
		{"sparse cover", usage(t, "a", "x: 1", 1), usage(t, "b", "x: 1, y: 1", 1), func(_, b *ingest.IndexUsage) { b.Sparse = true }, false},
		{"collation cover", usage(t, "a", "x: 1", 1), usage(t, "b", "x: 1, y: 1", 1), func(_, b *ingest.IndexUsage) { b.Collation = `{"locale":"fr"}` }, false},
		{"same collation", usage(t, "a", "x: 1", 1), usage(t, "b", "x: 1, y: 1", 1), func(a, b *ingest.IndexUsage) { a.Collation, b.Collation = `{"locale":"fr"}`, `{"locale":"fr"}` }, true},
		{"id", usage(t, "_id_", "_id: 1", 1), usage(t, "b", "_id: 1, y: 1", 1), nil, false},
	}
	for _, tt := range tests {
		a, b := tt.a, tt.b
		if tt.setup != nil {
			tt.setup(&a, &b)
		}
		_, got := redundant(a, []ingest.IndexUsage{a, b}, nil)
		if got != tt.want {
			t.Errorf("%s: redundant = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestRedundantByRecommendation(t *testing.T) {
	recs := []Recommendation{
		{DB: "db", Coll: "other", Keys: keys(t, "x: 1, y: 1")},
		{DB: "db", Coll: "c", Keys: keys(t, "x: 1, z: -1")},
	}
	f := ReviewIndexes(twoMembers(usage(t, "x_1", "x: 1", 30, 4, 4)), recs, now, DefaultOptions)
	if len(f.Redundant) != 1 || f.Redundant[0].ByRecommendation != 2 {
		t.Errorf("want x_1 redundant after recommendation #2: %+v", f.Redundant)
	}
}

// TestRedundantCoverIsUnused: a used prefix of an unused index is kept, so the
// drop list never removes both.
func TestRedundantCoverIsUnused(t *testing.T) {
	stats := twoMembers(
		usage(t, "email_1", "email: 1", 30, 50, 0),
		usage(t, "email_1_createdAt_1", "email: 1, createdAt: 1", 30, 0, 0),
	)
	f := ReviewIndexes(stats, nil, now, DefaultOptions)
	if len(f.Redundant) != 0 {
		t.Errorf("email_1 must not be redundant: %+v", f.Redundant)
	}
	if len(f.Unused) != 1 || f.Unused[0].Index.Name != "email_1_createdAt_1" {
		t.Errorf("unused: %+v", f.Unused)
	}
	if len(f.Kept) != 1 || f.Kept[0].Index.Name != "email_1" {
		t.Errorf("kept: %+v", f.Kept)
	}

	// Both idle: dropping both is fine.
	stats = twoMembers(
		usage(t, "email_1", "email: 1", 30, 0, 0),
		usage(t, "email_1_createdAt_1", "email: 1, createdAt: 1", 30, 0, 0),
	)
	f = ReviewIndexes(stats, nil, now, DefaultOptions)
	if len(f.Redundant) != 1 || len(f.Unused) != 2 {
		t.Errorf("both idle: redundant %d unused %d, want 1 and 2", len(f.Redundant), len(f.Unused))
	}
}
