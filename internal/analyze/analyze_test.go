package analyze

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/anand-codes-with-ai/mongo-advisor/internal/ingest"
	"github.com/anand-codes-with-ai/mongo-advisor/internal/shape"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// d builds a bson.D from alternating keys and values.
func d(kv ...any) bson.D {
	out := bson.D{}
	for i := 0; i < len(kv); i += 2 {
		out = append(out, bson.E{Key: kv[i].(string), Value: kv[i+1]})
	}
	return out
}

// keys parses "a:1,b:-1" into index keys.
func keys(t *testing.T, s string) []ingest.IndexKey {
	t.Helper()
	got := PlanIndexes("IXSCAN { " + s + " }")
	if len(got) != 1 {
		t.Fatalf("bad keys %q", s)
	}
	return got[0]
}

// sh makes a shape with stats from a find filter and sort.
func sh(filter, sort bson.D, count, examined, returned int64) shape.Shape {
	s := shape.Normalize(ingest.Op{DB: "db", Coll: "c", Cmd: "find", Filter: filter, Sort: sort})
	s.Count, s.DocsExamined, s.KeysExamined, s.NReturned = count, examined, examined, returned
	s.Plans = map[string]int64{"COLLSCAN": count}
	s.Collscans = count
	return s
}

func TestPlanIndexes(t *testing.T) {
	tests := []struct {
		in   string
		want []string
	}{
		{"COLLSCAN", nil},
		{"EXPRESS_IXSCAN { username: 1 }", []string{"{ username: 1 }"}},
		{"IXSCAN { status: 1, createdAt: -1 }", []string{"{ status: 1, createdAt: -1 }"}},
		{"IXSCAN { a: 1 }, IXSCAN { b: -1 }", []string{"{ a: 1 }", "{ b: -1 }"}},
		{`IXSCAN { _fts: "text", _ftsx: 1 }`, []string{`{ _fts: "text", _ftsx: 1 }`}},
		{"IDHACK", nil},
	}
	for _, tt := range tests {
		var got []string
		for _, k := range PlanIndexes(tt.in) {
			got = append(got, ingest.KeysString(k))
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("PlanIndexes(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestCandidate(t *testing.T) {
	tests := []struct {
		name         string
		filter, sort bson.D
		want         string
	}{
		{"esr", d("status", "x", "total", d("$gt", 1)), d("createdAt", -1), "{ status: 1, createdAt: -1, total: 1 }"},
		{"eq alphabetical", d("z", 1, "a", 1), nil, "{ a: 1, z: 1 }"},
		{"in is equality", d("a", d("$in", bson.A{1})), d("b", 1), "{ a: 1, b: 1 }"},
		{"sort on eq field dropped", d("a", 1), d("a", -1, "b", 1), "{ a: 1, b: 1 }"},
		{"range also sorted", d("a", d("$gt", 1)), d("a", -1), "{ a: -1 }"},
		{"other left out", d("a", 1, "b", d("$ne", 1)), nil, "{ a: 1 }"},
		{"nothing to index", d("b", d("$exists", true)), nil, "{  }"},
	}
	for _, tt := range tests {
		got := ingest.KeysString(segmentsOf(sh(tt.filter, tt.sort, 1, 1, 1)).candidate())
		if got != tt.want {
			t.Errorf("%s: got %s, want %s", tt.name, got, tt.want)
		}
	}
}

func TestServes(t *testing.T) {
	g := segmentsOf(sh(d("a", 1, "b", 1, "r", d("$lt", 5)), d("s", 1, "t", -1), 1, 1, 1))
	tests := []struct {
		index string
		want  bool
	}{
		{"a: 1, b: 1, s: 1, t: -1, r: 1", true},
		{"b: -1, a: 1, s: 1, t: -1, r: 1", true},      // eq order free
		{"a: 1, b: 1, s: -1, t: 1, r: 1", true},       // fully reversed sort
		{"a: 1, b: 1, s: 1, t: -1, r: 1, x: 1", true}, // trailing keys
		{"a: 1, b: 1, s: 1, t: 1, r: 1", false},       // mixed directions
		{"a: 1, b: 1, t: -1, s: 1, r: 1", false},      // sort order
		{"a: 1, s: 1, b: 1, t: -1, r: 1", false},      // sort before all eq
		{"a: 1, b: 1, s: 1, t: -1", false},            // range missing
		{"a: 1, b: 1, r: 1, s: 1, t: -1", false},      // ERS, not ESR
	}
	for _, tt := range tests {
		if got := serves(keys(t, tt.index), g); got != tt.want {
			t.Errorf("serves(%s) = %v, want %v", tt.index, got, tt.want)
		}
	}
}

func TestAnalyzeThresholdAndExisting(t *testing.T) {
	shapes := []shape.Shape{
		sh(d("a", 1), nil, 10, 10*99+10, 10),  // 99 wasted per execution: below 100
		sh(d("b", 1), nil, 10, 10*100+10, 10), // exactly 100: qualifies
		sh(d("c", 1), d("s", 1), 10, 10, 10),  // no waste, but in-memory sort
		sh(d("e", 1), nil, 10, 100000, 10),    // existing index serves it
		sh(d("$nor", bson.A{d("x", 1)}), nil, 1, 1000, 0),
	}
	shapes[2].SortStages = 10
	existing := map[string][]ingest.Index{
		"db.c": {
			{Name: "e_1", Keys: keys(t, "e: 1")},
			{Name: "b_partial", Keys: keys(t, "b: 1"), Partial: true}, // ignored
		},
	}
	res := Analyze(shapes, existing, nil, DefaultOptions)
	var got []string
	for _, r := range res.Recommendations {
		got = append(got, ingest.KeysString(r.Keys))
	}
	if want := []string{"{ b: 1 }", "{ c: 1, s: 1 }"}; !slices.Equal(got, want) {
		t.Errorf("recommendations %q, want %q", got, want)
	}
	if len(res.AlreadyIndexed) != 1 || res.AlreadyIndexed[0].Index.Name != "e_1" {
		t.Errorf("already indexed: %+v", res.AlreadyIndexed)
	}
	if res.Efficient != 1 || len(res.Unsupported) != 1 {
		t.Errorf("efficient %d unsupported %d, want 1 and 1", res.Efficient, len(res.Unsupported))
	}
}

func TestCountWaste(t *testing.T) {
	s := shape.Normalize(ingest.Op{DB: "db", Coll: "c", Cmd: "aggregate",
		Pipeline: bson.A{d("$match", d("a", 1)), d("$group", d("_id", 1))}})
	// COUNT_SCAN with the right index: keys only, one result.
	s.Count, s.KeysExamined, s.DocsExamined, s.NReturned = 1, 5000, 0, 1
	if w := Waste(s); w != 0 {
		t.Errorf("covered count waste = %d, want 0", w)
	}
	s.KeysExamined, s.DocsExamined = 0, 5000
	if w := Waste(s); w != 5000 {
		t.Errorf("collscan count waste = %d, want 5000", w)
	}
	if r := reasons(s); !slices.Contains(r, countReason) {
		t.Errorf("reasons %q lack %q", r, countReason)
	}
}

func TestCollation(t *testing.T) {
	fr := `{"locale":"fr"}`
	plain := sh(d("a", 1), nil, 1, 1000, 1)
	collated := plain
	collated.Collation = fr
	idx := func(c string) []ingest.Index {
		return []ingest.Index{{Name: "_id_", Keys: keys(t, "_id: 1"), Collation: c}, {Name: "a_1", Keys: keys(t, "a: 1"), Collation: c}}
	}
	frIndex := []ingest.Index{{Name: "_id_", Keys: keys(t, "_id: 1")}, {Name: "a_1", Keys: keys(t, "a: 1"), Collation: fr}}
	tests := []struct {
		name     string
		s        shape.Shape
		existing []ingest.Index
		served   bool
	}{
		{"simple query, simple index", plain, idx(""), true},
		{"simple query, collection default fr", plain, idx(fr), true},
		{"fr query, fr collection", collated, idx(fr), true},
		{"fr query, simple index", collated, idx(""), false},
		{"simple query, only the a index is fr", plain, frIndex, false},
		{"fr query, fr index on simple collection", collated, frIndex, true},
	}
	for _, tt := range tests {
		res := Analyze([]shape.Shape{tt.s}, map[string][]ingest.Index{"db.c": tt.existing}, nil, DefaultOptions)
		if got := len(res.AlreadyIndexed) == 1; got != tt.served {
			t.Errorf("%s: served %v, want %v", tt.name, got, tt.served)
		}
		if !tt.served && (len(res.Recommendations) != 1 || res.Recommendations[0].Collation != tt.s.Collation) {
			t.Errorf("%s: recommendations %+v", tt.name, res.Recommendations)
		}
	}
	// The same keys with and without collation are two indexes, never merged.
	res := Analyze([]shape.Shape{plain, collated}, nil, nil, DefaultOptions)
	if len(res.Recommendations) != 2 {
		t.Errorf("got %d recommendations, want 2", len(res.Recommendations))
	}
}

func TestMerge(t *testing.T) {
	shapes := []shape.Shape{
		sh(d("a", 1), nil, 1, 1000, 0),
		sh(d("a", 1, "b", 1), nil, 1, 500, 0),
		sh(d("a", 1), d("z", 1), 1, 300, 0), // { a, z } does not serve { a, b }, and vice versa
	}
	res := Analyze(shapes, nil, nil, DefaultOptions)
	if len(res.Recommendations) != 2 {
		t.Fatalf("got %d recommendations, want 2: %+v", len(res.Recommendations), res.Recommendations)
	}
	r := res.Recommendations[0]
	if ingest.KeysString(r.Keys) != "{ a: 1, b: 1 }" || r.Impact != 1500 || len(r.Shapes) != 2 {
		t.Errorf("merged recommendation wrong: %+v", r)
	}
}

func TestInWithSortNote(t *testing.T) {
	res := Analyze([]shape.Shape{sh(d("a", d("$in", bson.A{1, 2})), d("b", 1), 1, 1000, 1)}, nil, nil, DefaultOptions)
	if len(res.Recommendations) != 1 || len(res.Recommendations[0].Notes) != 1 {
		t.Fatalf("want one recommendation with a $in note: %+v", res.Recommendations)
	}
}

// TestAnalyzeFixture runs the whole pipeline on a real log, with existing
// indexes inferred from its plans.
func TestAnalyzeFixture(t *testing.T) {
	f, err := ingest.OpenLog(filepath.Join("..", "..", "testdata", "logv2", "mongod-8.2.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var g shape.Grouper
	var st ingest.Stats
	if err := ingest.ReadLog(f, &st, g.Add); err != nil {
		t.Fatal(err)
	}
	shapes := g.Shapes()
	res := Analyze(shapes, InferIndexes(shapes), nil, DefaultOptions)

	want := []string{
		"advisor_test.orders { customerId: 1, status: 1 } ",           // A + D
		"advisor_test.orders { region: 1, createdAt: 1 } ",            // C + G_getmore
		"advisor_test.orders { region: 1, status: 1, total: -1 } ",    // E
		"advisor_test.orders { status: 1, createdAt: -1, total: 1 } ", // B
		"m7.ev { dev: 1, kind: 1 } ",                                  // W_delete + W_update/W_upsert (+ bulkWrite)
		"m7.ev { kind: 1, dev: 1 } ",                                  // W_distinct (key dev appended) + W_count
		"m7.ev { dev: 1, n: -1 } ",                                    // W_fam_update: in-memory sort
		"m6.items { a: 1 } ",                                          // K_count: 2000 docs read
		`m6.items { s: 1 } {"locale":"en","strength":2}`,              // L_query_collation
		"m6.names { name: 1 } ",                                       // L_collection_collation
	}
	var got []string
	for _, r := range res.Recommendations {
		got = append(got, r.DB+"."+r.Coll+" "+ingest.KeysString(r.Keys)+" "+r.Collation)
	}
	if !slices.Equal(got, want) {
		t.Errorf("recommendations:\n got %q\nwant %q", got, want)
	}
	if res.Recommendations[0].Impact != (200000-25)+(40105-6) {
		t.Errorf("A+D impact = %d", res.Recommendations[0].Impact)
	}
	// Unsupported: I_hint, W_update_hint. Efficient: U_or (15 wasted), both
	// R_regex (89 each) and W_fam_remove (10).
	if len(res.Unsupported) != 2 || res.Efficient != 6 || len(res.AlreadyIndexed) != 0 {
		t.Errorf("unsupported %d efficient %d alreadyIndexed %d, want 2, 6, 0",
			len(res.Unsupported), res.Efficient, len(res.AlreadyIndexed))
	}
}

func TestInferIndexesCollation(t *testing.T) {
	s := sh(d("a", 1), nil, 1, 1000, 1)
	s.Collation = `{"locale":"fr"}`
	s.Plans = map[string]int64{"IXSCAN { a: 1 }": 1}
	res := Analyze([]shape.Shape{s}, InferIndexes([]shape.Shape{s}), nil, DefaultOptions)
	if len(res.AlreadyIndexed) != 1 || len(res.Recommendations) != 0 {
		t.Errorf("collated query on the index it used: %+v", res)
	}
}

func TestIndexName(t *testing.T) {
	r := Recommendation{Keys: keys(t, "username: 1, createdAt: -1")}
	if got := IndexName(r); got != "username_1_createdAt_-1" {
		t.Errorf("plain: %s", got)
	}
	r.Collation = `{"locale":"en","strength":2}`
	if got := IndexName(r); got != "username_1_createdAt_-1_en_strength_2" {
		t.Errorf("collated: %s", got)
	}
}

func TestDistinctKeyAppended(t *testing.T) {
	op := ingest.Op{DB: "db", Coll: "c", Cmd: "distinct", Filter: d("a", 1), DistinctKey: "b"}
	s := shape.Normalize(op)
	s.Count, s.DocsExamined, s.NReturned = 1, 5000, 3
	res := Analyze([]shape.Shape{s}, nil, nil, DefaultOptions)
	if len(res.Recommendations) != 1 || ingest.KeysString(res.Recommendations[0].Keys) != "{ a: 1, b: 1 }" {
		t.Fatalf("got %+v", res.Recommendations)
	}
	// The key already in the filter is not repeated.
	op.Filter = d("b", d("$gt", 1))
	s = shape.Normalize(op)
	s.Count, s.DocsExamined = 1, 5000
	res = Analyze([]shape.Shape{s}, nil, nil, DefaultOptions)
	if got := ingest.KeysString(res.Recommendations[0].Keys); got != "{ b: 1 }" {
		t.Errorf("got %s", got)
	}
}

func TestWriteLoadNote(t *testing.T) {
	read := sh(d("a", 1), nil, 10, 1000, 1)
	write := shape.Normalize(ingest.Op{DB: "db", Coll: "c", Cmd: "update", Filter: d("b", 1)})
	write.Count, write.DocsExamined = 5, 1000
	five := []ingest.Index{}
	for _, k := range []string{"_id: 1", "x: 1", "y: 1", "z: 1", "w: 1"} {
		five = append(five, ingest.Index{Keys: keys(t, k)})
	}
	note := func(inserts int, existing []ingest.Index) bool {
		res := Analyze([]shape.Shape{read, write}, map[string][]ingest.Index{"db.c": existing},
			map[string]int{"db.c": inserts}, DefaultOptions)
		for _, r := range res.Recommendations {
			for _, n := range r.Notes {
				if strings.HasPrefix(n, "write-heavy") {
					return true
				}
			}
		}
		return false
	}
	if note(0, five) {
		t.Error("5 writes vs 10 reads: no note expected")
	}
	if !note(5, five) {
		t.Error("10 writes vs 10 reads with 5 indexes: note expected")
	}
	if note(5, five[:4]) {
		t.Error("4 indexes: no note expected")
	}
}

func TestOr(t *testing.T) {
	or := func(filter bson.D, sort bson.D) shape.Shape {
		return sh(filter, sort, 10, 10000, 10)
	}
	recs := func(s shape.Shape, existing ...string) (got []string, res Result) {
		var ixs []ingest.Index
		for i, k := range existing {
			ixs = append(ixs, ingest.Index{Name: fmt.Sprint("ix", i), Keys: keys(t, k)})
		}
		res = Analyze([]shape.Shape{s}, map[string][]ingest.Index{"db.c": ixs}, nil, DefaultOptions)
		for _, r := range res.Recommendations {
			got = append(got, ingest.KeysString(r.Keys))
		}
		slices.Sort(got)
		return got, res
	}

	// Outer equality and the sort go into every branch index.
	s := or(d("t", 1, "$or", bson.A{d("a", 1), d("b", d("$gt", 1))}), d("z", -1))
	got, res := recs(s)
	if want := []string{"{ a: 1, t: 1, z: -1 }", "{ t: 1, z: -1, b: 1 }"}; !slices.Equal(got, want) {
		t.Errorf("both missing: %q, want %q", got, want)
	}
	if res.Recommendations[0].Impact != 9990/2 || !strings.HasPrefix(res.Recommendations[0].Notes[0], "$or: ") {
		t.Errorf("impact %d notes %q", res.Recommendations[0].Impact, res.Recommendations[0].Notes)
	}

	// One branch already indexed: only the other is recommended, the note names the existing one.
	got, res = recs(s, "_id: 1", "t: 1, a: 1, z: -1")
	if want := []string{"{ t: 1, z: -1, b: 1 }"}; !slices.Equal(got, want) {
		t.Errorf("one missing: %q, want %q", got, want)
	}
	if n := res.Recommendations[0].Notes[0]; !strings.Contains(n, "(exists: ix1)") || res.Recommendations[0].Impact != 9990 {
		t.Errorf("note %q impact %d", n, res.Recommendations[0].Impact)
	}

	// Every branch indexed: already indexed, nothing recommended.
	got, res = recs(s, "t: 1, a: 1, z: -1", "t: 1, z: -1, b: 1")
	if len(got) != 0 || len(res.AlreadyIndexed) != 1 {
		t.Errorf("all indexed: recs %q alreadyIndexed %d", got, len(res.AlreadyIndexed))
	}

	// A branch with nothing to index makes the $or unindexable.
	got, res = recs(or(d("$or", bson.A{d("a", 1), d("b", d("$ne", 1))}), nil))
	if len(got) != 0 || len(res.Unsupported) != 1 || res.Unsupported[0].Unsupported != "$or branch with no indexable field" {
		t.Errorf("unindexable branch: recs %q unsupported %+v", got, res.Unsupported)
	}
}
