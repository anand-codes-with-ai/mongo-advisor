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
		{"regex literal", find(d("a", bson.Regex{Pattern: "^x"}), nil), "db.c find {a:other}"},
		{"fields sorted", find(d("z", 1, "a", 1), nil), "db.c find {a:eq,z:eq}"},
		{"sort kept in order", find(d("a", 1), d("z", int32(-1), "b", 1.0)), "db.c find {a:eq} sort{z:-1,b:1}"},
		{"and flattened, best class wins", find(d("$and", A{d("a", d("$gt", 1)), d("a", 2, "b", 3)}), nil), "db.c find {a:eq,b:eq}"},
		{"comment ignored", find(d("$comment", "x", "a", 1), nil), "db.c find {a:eq}"},
		{"or unsupported", find(d("$or", A{d("a", 1), d("b", 1)}), nil), "db.c find unsupported($or)"},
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

// TestGroupFixtures checks that real logs and profiler output from every
// version yield the same shapes.
func TestGroupFixtures(t *testing.T) {
	want := []string{
		"advisor_test.orders aggregate {region:eq,status:eq} sort{total:-1}",
		"advisor_test.orders find unsupported($or)",
		"advisor_test.orders find {_id:eq,customerId:other}",
		"advisor_test.orders find {createdAt:range,region:eq}",
		"advisor_test.orders find {customerId:eq,status:eq}",
		"advisor_test.orders find {customerId:eq}",
		"advisor_test.orders find {region:eq} sort{createdAt:1}",
		"advisor_test.orders find {status:eq,total:range} sort{createdAt:-1}",
		"advisor_test.users find {email:eq}",
	}
	for _, v := range []string{"6.0", "7.0", "8.2"} {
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
