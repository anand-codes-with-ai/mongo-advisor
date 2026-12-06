package shape

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/anand-codes-with-ai/mongo-advisor/internal/ingest"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type D = bson.D
type A = bson.A

// d builds a bson.D from alternating keys and values.
func d(kv ...any) D {
	out := D{}
	for i := 0; i < len(kv); i += 2 {
		out = append(out, bson.E{Key: kv[i].(string), Value: kv[i+1]})
	}
	return out
}

func find(filter, sort D) ingest.Op {
	return ingest.Op{DB: "db", Coll: "c", Cmd: "find", Filter: filter, Sort: sort}
}

func agg(stages ...D) ingest.Op {
	p := A{}
	for _, s := range stages {
		p = append(p, s)
	}
	return ingest.Op{DB: "db", Coll: "c", Cmd: "aggregate", Pipeline: p}
}

func collated(op ingest.Op, c string) ingest.Op { op.Collation = c; return op }
func hinted(op ingest.Op) ingest.Op             { op.Hint = true; return op }

func TestNormalize(t *testing.T) {
	tests := []struct {
		name string
		op   ingest.Op
		want string
	}{
		{"empty", find(nil, nil), "db.c find {}"},
		{"implicit eq", find(d("a", 5), nil), "db.c find {a:eq}"},
		{"explicit eq", find(d("a", d("$eq", 5)), nil), "db.c find {a:eq}"},
		{"null eq", find(d("a", nil), nil), "db.c find {a:eq}"},
		{"embedded doc eq", find(d("a", d("x", 1)), nil), "db.c find {a:eq}"},
		{"array eq", find(d("a", A{1, 2}), nil), "db.c find {a:eq}"},
		{"date value is eq", find(d("a", bson.NewDateTimeFromTime(time.Unix(0, 0))), nil), "db.c find {a:eq}"},
		{"range", find(d("a", d("$gte", 1, "$lt", 9)), nil), "db.c find {a:range}"},
		{"in", find(d("a", d("$in", A{1, 2})), nil), "db.c find {a:in}"},
		{"other ops", find(d("a", d("$ne", 1), "b", d("$exists", true)), nil), "db.c find {a:other,b:other}"},
		{"prefix regex is range", find(d("a", bson.Regex{Pattern: "^x"}), nil), "db.c find {a:range}"},
		{"\\A prefix regex", find(d("a", bson.Regex{Pattern: `\Ax`}), nil), "db.c find {a:range}"},
		{"unanchored regex", find(d("a", bson.Regex{Pattern: "x"}), nil), "db.c find {a:other}"},
		{"case-insensitive regex", find(d("a", bson.Regex{Pattern: "^x", Options: "i"}), nil), "db.c find {a:other}"},
		{"multiline regex", find(d("a", bson.Regex{Pattern: "^x", Options: "m"}), nil), "db.c find {a:other}"},
		{"$regex string", find(d("a", d("$regex", "^x")), nil), "db.c find {a:range}"},
		{"$regex with $options i", find(d("a", d("$regex", "^x", "$options", "i")), nil), "db.c find {a:other}"},
		{"$regex literal", find(d("a", d("$regex", bson.Regex{Pattern: "^x", Options: "s"})), nil), "db.c find {a:range}"},
		{"collation", collated(find(d("a", 1), nil), `{"locale":"fr"}`), `db.c find {a:eq} collation{"locale":"fr"}`},
		{"hint unsupported", hinted(find(d("a", 1), nil)), "db.c find unsupported(hint)"},
		{"count", ingest.Op{DB: "db", Coll: "c", Cmd: "count", Filter: d("a", 1)}, "db.c count {a:eq}"},
		{"distinct", ingest.Op{DB: "db", Coll: "c", Cmd: "distinct", Filter: d("a", 1), DistinctKey: "b"}, "db.c distinct {a:eq} key{b}"},
		{"update", ingest.Op{DB: "db", Coll: "c", Cmd: "update", Filter: d("a", d("$gt", 1))}, "db.c update {a:range}"},
		{"agg count", agg(d("$match", d("a", 1)), d("$group", d("_id", 1))), "db.c aggregate {a:eq} count"},
		{"agg $count after sort", agg(d("$match", d("a", 1)), d("$sort", d("b", 1)), d("$count", "n")), "db.c aggregate {a:eq} sort{b:1} count"},
		{"fields sorted", find(d("z", 1, "a", 1), nil), "db.c find {a:eq,z:eq}"},
		{"sort kept in order", find(d("a", 1), d("z", int32(-1), "b", 1.0)), "db.c find {a:eq} sort{z:-1,b:1}"},
		{"and flattened, best class wins", find(d("$and", A{d("a", d("$gt", 1)), d("a", 2, "b", 3)}), nil), "db.c find {a:eq,b:eq}"},
		{"comment ignored", find(d("$comment", "x", "a", 1), nil), "db.c find {a:eq}"},
		{"or", find(d("$or", A{d("b", 1), d("a", 1)}), nil), "db.c find {} or[{a:eq}|{b:eq}]"},
		{"or with outer fields and sort", find(d("t", 1, "$or", A{d("a", d("$gt", 1)), d("b", 1, "c", 1)}), d("z", -1)), "db.c find {t:eq} or[{a:range}|{b:eq,c:eq}] sort{z:-1}"},
		{"or inside and", find(d("$and", A{d("t", 1), d("$or", A{d("a", 1), d("b", 1)})}), nil), "db.c find {t:eq} or[{a:eq}|{b:eq}]"},
		{"one-branch or is plain", find(d("t", 1, "$or", A{d("a", 1)}), nil), "db.c find {a:eq,t:eq}"},
		{"two ors unsupported", find(d("$and", A{d("$or", A{d("a", 1), d("b", 1)}), d("$or", A{d("c", 1), d("e", 1)})}), nil), "db.c find unsupported(more than one $or)"},
		{"nested or unsupported", find(d("$or", A{d("a", 1), d("$or", A{d("b", 1), d("c", 1)})}), nil), "db.c find unsupported(nested $or)"},
		{"nor unsupported", find(d("$nor", A{d("a", 1)}), nil), "db.c find unsupported($nor)"},
		{"expr unsupported", find(d("$expr", d()), nil), "db.c find unsupported($expr)"},
		{"sort meta unsupported", find(nil, d("s", d("$meta", "textScore"))), "db.c find unsupported(sort on s is not 1/-1)"},
		{"agg match sort", agg(d("$match", d("a", 1)), d("$sort", d("b", -1)), d("$limit", 1)), "db.c aggregate {a:eq} sort{b:-1}"},
		{"agg merged matches", agg(d("$match", d("a", 1)), d("$match", d("b", d("$lt", 1)))), "db.c aggregate {a:eq,b:range}"},
		{"agg sort not adjacent", agg(d("$match", d("a", 1)), d("$project", d("a", 1)), d("$sort", d("b", 1))), "db.c aggregate {a:eq}"},
		{"agg no leading match", agg(d("$group", d("_id", "$a"))), "db.c aggregate unsupported(pipeline does not start with $match)"},
		{"agg empty", agg(), "db.c aggregate unsupported(pipeline does not start with $match)"},
	}
	for _, tt := range tests {
		if got := Normalize(tt.op).Key; got != tt.want {
			t.Errorf("%s: got %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestGroupStats(t *testing.T) {
	t0 := time.Unix(100, 0)
	ops := []ingest.Op{
		{DB: "db", Coll: "c", Cmd: "find", Filter: d("a", 1), DocsExamined: 10, NReturned: 1, PlanSummary: "COLLSCAN", QueryHash: "H", Time: t0},
		{DB: "db", Coll: "c", Cmd: "find", Filter: d("a", 2), DocsExamined: 20, NReturned: 2, PlanSummary: "IXSCAN { b: 1 }", HasSortStage: true, Time: t0.Add(time.Second)},
		{DB: "db", Coll: "c", Cmd: "find", Filter: d("a", 2), DocsExamined: 5, NReturned: 5, GetMore: true, PlanSummary: "IXSCAN { b: 1 }", Time: t0.Add(2 * time.Second)},
	}
	got := Group(ops)
	if len(got) != 1 {
		t.Fatalf("got %d shapes, want 1", len(got))
	}
	s := got[0]
	if s.Count != 2 || s.GetMores != 1 || s.DocsExamined != 35 || s.NReturned != 8 ||
		s.Collscans != 1 || s.SortStages != 1 || s.Plans["IXSCAN { b: 1 }"] != 1 || s.QueryHashes["H"] != 1 ||
		!s.First.Equal(t0) || !s.Last.Equal(t0.Add(2*time.Second)) {
		t.Errorf("stats wrong: %+v", s.Stats)
	}
}

func TestGrouperMax(t *testing.T) {
	g := Grouper{Max: 2}
	for _, f := range []string{"a", "b", "a", "c", "d", "b"} {
		g.Add(find(d(f, 1), nil))
	}
	got := g.Shapes()
	if len(got) != 2 || g.Dropped != 2 || got[0].Count != 2 || got[1].Count != 2 {
		t.Errorf("shapes %d dropped %d, want 2 shapes of 2 ops and 2 dropped", len(got), g.Dropped)
	}
}

// TestGroupFixtures checks that real logs and profiler output from every
// version yield the same shapes.
func TestGroupFixtures(t *testing.T) {
	want := []string{
		"advisor_test.orders aggregate {region:eq,status:eq} sort{total:-1}",
		"advisor_test.orders find {} or[{customerId:eq}|{region:eq}]",
		"advisor_test.orders find {_id:eq,customerId:other}",
		"advisor_test.orders find {createdAt:range,region:eq}",
		"advisor_test.orders find {customerId:eq,status:eq}",
		"advisor_test.orders find {customerId:eq}",
		"advisor_test.orders find {region:eq} sort{createdAt:1}",
		"advisor_test.orders find {status:eq,total:range} sort{createdAt:-1}",
		"advisor_test.users find {email:eq}",
		"m6.items aggregate {a:eq} count",                            // K_count
		"m6.items find unsupported(hint)",                            // I_hint
		`m6.items find {s:eq} collation{"locale":"en","strength":2}`, // L_query_collation
		"m6.items find {s:other}",                                    // R_regex_ci
		"m6.items find {s:range}",                                    // R_regex_prefix
		"m6.names find {name:eq}",                                    // L_collection_collation
		"m7.ev count {kind:eq}",                                      // W_count
		"m7.ev delete {dev:eq,kind:eq}",                              // W_delete
		"m7.ev distinct {kind:eq} key{dev}",                          // W_distinct
		"m7.ev findAndModify {dev:eq}",                               // W_fam_remove
		"m7.ev findAndModify {dev:eq} sort{n:-1}",                    // W_fam_update
		"m7.ev update unsupported(hint)",                             // W_update_hint
		"m7.ev update {dev:eq}",                                      // W_update, W_upsert (+ bulkWrite update)
	}
	for _, v := range []string{"6.0", "7.0", "8.2"} {
		want := want
		want = slices.Clone(want)
		slices.Sort(want)
		if v == "8.2" { // bulkWrite delete statement
			want = slices.Insert(want, slices.Index(want, "m7.ev delete {dev:eq,kind:eq}")+1, "m7.ev delete {dev:eq}")
		}
		for source, ops := range map[string][]ingest.Op{"log": logOps(t, v), "profile": profileOps(t, v)} {
			var keys []string
			for _, s := range Group(ops) {
				keys = append(keys, s.Key)
				if s.Key == "advisor_test.orders find {createdAt:range,region:eq}" && (s.Count != 1 || s.GetMores != 2) {
					t.Errorf("%s %s getMore grouping: count %d getMores %d", v, source, s.Count, s.GetMores)
				}
			}
			if !slices.Equal(keys, want) {
				t.Errorf("%s %s shapes:\n got %q\nwant %q", v, source, keys, want)
			}
		}
	}
}

func logOps(t *testing.T, version string) []ingest.Op {
	t.Helper()
	f, err := ingest.OpenLog(filepath.Join("..", "..", "testdata", "logv2", "mongod-"+version+".log"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var st ingest.Stats
	var ops []ingest.Op
	err = ingest.ReadLog(f, &st, func(op ingest.Op) { ops = append(ops, op) })
	if err != nil {
		t.Fatal(err)
	}
	return ops
}

func profileOps(t *testing.T, version string) []ingest.Op {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "profile", "profile-"+version+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var st ingest.Stats
	var ops []ingest.Op
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
		var raw bson.Raw
		if err := bson.UnmarshalExtJSON(line, false, &raw); err != nil {
			t.Fatal(err)
		}
		if op, ok := ingest.DecodeProfile(raw, &st); ok {
			ops = append(ops, op)
		}
	}
	return ops
}
