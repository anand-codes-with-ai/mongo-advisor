// Package analyze scores query shapes, builds ESR index candidates, checks
// them against existing indexes and merges them into ranked recommendations.
package analyze

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/anand-codes-with-ai/mongo-advisor/internal/ingest"
	"github.com/anand-codes-with-ai/mongo-advisor/internal/shape"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// Options tunes when a shape gets a recommendation.
type Options struct {
	// MinWaste is the average wasted reads per execution at or above which a
	// shape is worth indexing. Shapes with an in-memory sort always qualify.
	MinWaste int64
	// MinWindow is the shortest $indexStats observation window (on every
	// member) before an index with no use may be called unused.
	MinWindow time.Duration
}

// DefaultOptions are the CLI defaults.
var DefaultOptions = Options{MinWaste: 100, MinWindow: 7 * 24 * time.Hour}

// Recommendation is one index to create.
type Recommendation struct {
	DB, Coll   string
	Keys       []ingest.IndexKey
	Collation  string // ingest.CollationKey to create it with; "" for the collection default
	Impact     int64  // wasted reads of the shapes it serves
	Executions int64  // executions of those shapes
	Examined   int64  // max(keysExamined, docsExamined) of those shapes
	Returned   int64
	Shapes     []string // shape keys it serves
	Reasons    []string // COLLSCAN, in-memory sort, examined/returned ratio
	Plans      []string // current plans of those shapes
	Notes      []string
}

// AlreadyIndexed is a wasteful shape that an existing index should serve: the
// planner chose another plan, or the indexed fields are not selective.
type AlreadyIndexed struct {
	Shape  shape.Shape
	Index  ingest.Index
	Waste  int64
	Reason string
}

type Result struct {
	Recommendations []Recommendation // ranked by Impact
	AlreadyIndexed  []AlreadyIndexed
	Unsupported     []shape.Shape
	Efficient       int // supported shapes below the waste threshold
}

// Waste is the reads a shape did beyond what it returned:
// max(keysExamined, docsExamined) - nReturned, so index-only (covered) scans
// count too. A count returns one number however many documents match; with
// the right index it reads keys only (COUNT_SCAN), so its waste is the
// documents it read.
func Waste(s shape.Shape) int64 {
	if s.CountLike {
		return s.DocsExamined
	}
	w := max(s.KeysExamined, s.DocsExamined) - s.NReturned
	return max(w, 0)
}

// Analyze turns shapes into recommendations. existing maps "db.coll" to its
// indexes; for collections missing from it no index is known. inserts counts
// recorded insert commands per "db.coll", for the write-load note.
func Analyze(shapes []shape.Shape, existing map[string][]ingest.Index, inserts map[string]int, opts Options) Result {
	var res Result
	byKey := map[string]*Recommendation{}
	segsByRec := map[string][]segments{}
	for _, s := range shapes {
		if s.Unsupported != "" {
			res.Unsupported = append(res.Unsupported, s)
			continue
		}
		waste := Waste(s)
		if waste/max(s.Count, 1) < opts.MinWaste && s.SortStages == 0 {
			res.Efficient++
			continue
		}
		ns := s.DB + "." + s.Coll
		recommend := func(seg segments, cand []ingest.IndexKey, waste int64) *Recommendation {
			k := ns + " " + ingest.KeysString(cand) + " " + s.Collation
			r, ok := byKey[k]
			if !ok {
				r = &Recommendation{DB: s.DB, Coll: s.Coll, Keys: cand, Collation: s.Collation}
				byKey[k] = r
			}
			r.add(s, waste)
			segsByRec[k] = append(segsByRec[k], seg)
			return r
		}
		if len(s.Branches) > 0 {
			if !orBranches(&res, s, existing[ns], waste, recommend) {
				s.Unsupported = "$or branch with no indexable field"
				res.Unsupported = append(res.Unsupported, s)
			}
			continue
		}
		seg := segmentsOf(s)
		cand := seg.candidate()
		if len(cand) == 0 {
			res.Efficient++
			continue
		}
		if ix, ok := servedBy(existing[ns], seg, s.Collation); ok {
			res.AlreadyIndexed = append(res.AlreadyIndexed, AlreadyIndexed{s, ix, waste, reasons(s)[0]})
			continue
		}
		recommend(seg, cand, waste)
	}

	merge(byKey, segsByRec)
	writeLoad(byKey, shapes, existing, inserts)

	for _, r := range byKey {
		r.Reasons = dedupe(r.Reasons)
		if len(r.Reasons) > 1 {
			r.Reasons = slices.DeleteFunc(r.Reasons, func(s string) bool { return s == fallbackReason })
		}
		r.Plans = dedupe(r.Plans)
		r.Notes = dedupe(r.Notes)
		res.Recommendations = append(res.Recommendations, *r)
	}
	sort.Slice(res.Recommendations, func(i, j int) bool {
		a, b := res.Recommendations[i], res.Recommendations[j]
		if a.Impact != b.Impact {
			return a.Impact > b.Impact
		}
		return a.DB+a.Coll+ingest.KeysString(a.Keys) < b.DB+b.Coll+ingest.KeysString(b.Keys)
	})
	return res
}

// orBranches handles an $or shape. MongoDB uses indexes for an $or only when
// every branch has one; otherwise it scans the collection. So each branch
// (with the fields outside the $or) gets its own ESR index, those that exist
// are reused, and the missing ones are recommended together, splitting the
// shape's waste between them. It returns false if a branch has no field an
// index could use.
// https://www.mongodb.com/docs/manual/reference/operator/query/or/#-or-clauses-and-indexes
func orBranches(res *Result, s shape.Shape, existing []ingest.Index, waste int64,
	recommend func(segments, []ingest.IndexKey, int64) *Recommendation) bool {
	type branch struct {
		seg   segments
		cand  []ingest.IndexKey
		index ingest.Index
		found bool
	}
	var all, missing []branch
	for _, preds := range s.Branches {
		b := s
		b.Preds = mergePreds(s.Preds, preds)
		var br branch
		br.seg = segmentsOf(b)
		br.cand = br.seg.candidate()
		if len(br.cand) == 0 {
			return false
		}
		br.index, br.found = servedBy(existing, br.seg, s.Collation)
		all = append(all, br)
		if !br.found {
			missing = append(missing, br)
		}
	}
	if len(missing) == 0 {
		res.AlreadyIndexed = append(res.AlreadyIndexed, AlreadyIndexed{s, all[0].index, waste, reasons(s)[0]})
		return true
	}
	parts := make([]string, len(all))
	for i, br := range all {
		parts[i] = ingest.KeysString(br.cand)
		if br.found {
			parts[i] += " (exists: " + br.index.Name + ")"
		}
	}
	// "start with": a branch index may be merged into a longer one.
	note := fmt.Sprintf("$or: MongoDB uses indexes only when every branch has one, else it scans the collection; the branches need indexes starting with %s",
		strings.Join(parts, " and "))
	for _, br := range missing {
		r := recommend(br.seg, br.cand, waste/int64(len(missing)))
		r.Notes = append(r.Notes, note)
	}
	return true
}

// mergePreds is outer plus branch predicates, sorted by path; for a field in
// both, the more index-useful class wins.
func mergePreds(outer, branch []shape.Pred) []shape.Pred {
	best := map[string]shape.Class{}
	for _, p := range append(slices.Clone(outer), branch...) {
		if c, ok := best[p.Path]; !ok || p.Class.Rank() > c.Rank() {
			best[p.Path] = p.Class
		}
	}
	out := make([]shape.Pred, 0, len(best))
	for p, c := range best {
		out = append(out, shape.Pred{Path: p, Class: c})
	}
	slices.SortFunc(out, func(a, b shape.Pred) int { return strings.Compare(a.Path, b.Path) })
	return out
}

// IndexName is the name to create r with: MongoDB's default (a_1_b_-1), plus
// the collation for a collated index, e.g. username_1_en_strength_2.
func IndexName(r Recommendation) string {
	parts := make([]string, 0, len(r.Keys))
	for _, k := range r.Keys {
		parts = append(parts, k.Path+"_"+strconv.Itoa(k.Dir))
	}
	name := strings.Join(parts, "_")
	if r.Collation != "" {
		var c bson.D
		if err := bson.UnmarshalExtJSON([]byte(r.Collation), false, &c); err == nil {
			for _, e := range c {
				if e.Key == "locale" {
					name += fmt.Sprintf("_%v", e.Value)
				} else {
					name += fmt.Sprintf("_%s_%v", e.Key, e.Value)
				}
			}
		}
	}
	return name
}

func (r *Recommendation) add(s shape.Shape, waste int64) {
	r.Impact += waste
	r.Executions += s.Count
	r.Examined += max(s.KeysExamined, s.DocsExamined)
	r.Returned += s.NReturned
	r.Shapes = append(r.Shapes, s.Key)
	r.Reasons = append(r.Reasons, reasons(s)...)
	for p := range s.Plans {
		r.Plans = append(r.Plans, p)
	}
	for _, p := range s.Preds {
		if p.Class == shape.In && len(s.Sort) > 0 {
			r.Notes = append(r.Notes, fmt.Sprintf("%s uses $in with a sort: treated as equality; with 201+ values MongoDB treats it as a range (ESR guideline)", p.Path))
		}
	}
}

// writeHeavyIndexes is how many indexes a write-heavy collection must already
// have before a new one gets a write-cost note.
const writeHeavyIndexes = 5

// writeLoad notes recommendations on collections that recorded at least as
// many writes as reads and already have writeHeavyIndexes indexes: every
// index slows every insert, and every update of its fields.
func writeLoad(byKey map[string]*Recommendation, shapes []shape.Shape, existing map[string][]ingest.Index, inserts map[string]int) {
	reads, writes := map[string]int64{}, map[string]int64{}
	for ns, n := range inserts {
		writes[ns] += int64(n)
	}
	for _, s := range shapes {
		ns := s.DB + "." + s.Coll
		switch s.Cmd {
		case "update", "delete", "findAndModify":
			writes[ns] += s.Count
		default:
			reads[ns] += s.Count
		}
	}
	for _, r := range byKey {
		ns := r.DB + "." + r.Coll
		w, n := writes[ns], len(existing[ns])
		if w > 0 && w >= reads[ns] && n >= writeHeavyIndexes {
			r.Notes = append(r.Notes, fmt.Sprintf(
				"write-heavy collection: %d writes vs %d reads recorded and %d indexes already; each index slows every insert and every update of its fields", w, reads[ns], n))
		}
	}
}

// merge folds a recommendation into a longer one on the same collection that
// also serves all its shapes, e.g. { a: 1 } into { a: 1, b: 1 }.
func merge(byKey map[string]*Recommendation, segs map[string][]segments) {
	keys := make([]string, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, x := range keys {
		rx := byKey[x]
		var best string
		for _, y := range keys {
			ry, ok := byKey[y]
			if !ok || y == x || ry.DB != rx.DB || ry.Coll != rx.Coll || ry.Collation != rx.Collation || len(ry.Keys) <= len(rx.Keys) {
				continue
			}
			if !servesAll(ry.Keys, segs[x]) {
				continue
			}
			if best == "" || len(ry.Keys) > len(byKey[best].Keys) {
				best = y
			}
		}
		if best == "" {
			continue
		}
		rb := byKey[best]
		rb.Impact += rx.Impact
		rb.Executions += rx.Executions
		rb.Examined += rx.Examined
		rb.Returned += rx.Returned
		rb.Shapes = append(rb.Shapes, rx.Shapes...)
		rb.Reasons = append(rb.Reasons, rx.Reasons...)
		rb.Plans = append(rb.Plans, rx.Plans...)
		rb.Notes = append(rb.Notes, rx.Notes...)
		segs[best] = append(segs[best], segs[x]...)
		delete(byKey, x)
	}
}

func servesAll(keys []ingest.IndexKey, segs []segments) bool {
	for _, s := range segs {
		if !serves(keys, s) {
			return false
		}
	}
	return true
}

func reasons(s shape.Shape) []string {
	var out []string
	if s.Collscans > 0 {
		out = append(out, "COLLSCAN")
	}
	if s.SortStages > 0 {
		out = append(out, "in-memory sort")
	}
	switch {
	case s.CountLike:
		out = append(out, countReason)
	case max(s.KeysExamined, s.DocsExamined) >= 10*max(s.NReturned, 1):
		out = append(out, ratioReason)
	}
	if len(out) == 0 {
		out = append(out, fallbackReason)
	}
	return out
}

const (
	ratioReason    = "examined 10x+ returned"
	countReason    = "count reads documents, not just index keys"
	fallbackReason = "examined more than returned"
)

func dedupe(s []string) []string {
	slices.Sort(s)
	return slices.Compact(s)
}

// segments is a shape in ESR terms.
type segments struct {
	eq    []string // equality and $in fields, sorted
	sort  []shape.SortKey
	rng   []string // range fields not in the sort, sorted
	extra string   // distinct key not in the filter: appended so the index covers it
}

func segmentsOf(s shape.Shape) segments {
	var g segments
	isEq := map[string]bool{}
	for _, p := range s.Preds {
		if p.Class == shape.Eq || p.Class == shape.In {
			g.eq = append(g.eq, p.Path)
			isEq[p.Path] = true
		}
	}
	inSort := map[string]bool{}
	for _, k := range s.Sort {
		if !isEq[k.Path] {
			g.sort = append(g.sort, k)
			inSort[k.Path] = true
		}
	}
	for _, p := range s.Preds { // $ne, $exists, $regex, ... are left out
		if p.Class == shape.Range && !inSort[p.Path] {
			g.rng = append(g.rng, p.Path)
		}
	}
	if k := s.DistinctKey; k != "" && !slices.Contains(g.eq, k) && !slices.Contains(g.rng, k) && !inSort[k] {
		g.extra = k
	}
	return g // Preds are sorted by path, so eq and rng are too
}

// candidate is the ESR index: equality, then sort, then range.
func (g segments) candidate() []ingest.IndexKey {
	var keys []ingest.IndexKey
	for _, p := range g.eq {
		keys = append(keys, ingest.IndexKey{Path: p, Dir: 1})
	}
	for _, k := range g.sort {
		keys = append(keys, ingest.IndexKey{Path: k.Path, Dir: k.Dir})
	}
	for _, p := range g.rng {
		keys = append(keys, ingest.IndexKey{Path: p, Dir: 1})
	}
	if g.extra != "" {
		keys = append(keys, ingest.IndexKey{Path: g.extra, Dir: 1})
	}
	return keys
}

// servedBy returns an existing index that serves the shape. Partial, sparse
// and non-btree indexes are not considered: they may not apply. The index
// collation must be the query's: the one it names, else the collection
// default, which the _id index carries.
func servedBy(indexes []ingest.Index, g segments, collation string) (ingest.Index, bool) {
	if collation == "" {
		collation = DefaultCollation(indexes)
	}
	for _, ix := range indexes {
		if ix.Btree() && !ix.Partial && !ix.Sparse && ix.Collation == collation && serves(ix.Keys, g) {
			return ix, true
		}
	}
	return ingest.Index{}, false
}

// serves reports whether an index with keys serves g the ESR way: its first
// keys are the equality fields in any order, then the sort keys (all in the
// same or all in reverse direction), then the range fields in any order.
// Extra trailing keys are fine.
func serves(keys []ingest.IndexKey, g segments) bool {
	n := len(g.eq) + len(g.sort) + len(g.rng)
	if n == 0 || len(keys) < n {
		return false
	}
	if !sameSet(keys[:len(g.eq)], g.eq) {
		return false
	}
	sortKeys := keys[len(g.eq) : len(g.eq)+len(g.sort)]
	flip := 0
	for i, k := range g.sort {
		if sortKeys[i].Path != k.Path {
			return false
		}
		f := 1
		if sortKeys[i].Dir != k.Dir {
			f = -1
		}
		if flip == 0 {
			flip = f
		} else if f != flip {
			return false
		}
	}
	return sameSet(keys[len(g.eq)+len(g.sort):n], g.rng)
}

// DefaultCollation is the collection default collation: the _id index's.
func DefaultCollation(indexes []ingest.Index) string {
	for _, ix := range indexes {
		if isID(ix) {
			return ix.Collation
		}
	}
	return ""
}

func sameSet(keys []ingest.IndexKey, paths []string) bool {
	if len(keys) != len(paths) {
		return false
	}
	got := make([]string, len(keys))
	for i, k := range keys {
		got[i] = k.Path
	}
	slices.Sort(got)
	return slices.Equal(got, paths) // paths are sorted
}

var planIndexRE = regexp.MustCompile(`\{ ([^{}]*) \}`)

// PlanIndexes extracts the index key patterns from a planSummary such as
// "IXSCAN { a: 1, b: -1 }" or "IXSCAN { a: 1 }, IXSCAN { b: 1 }". COLLSCAN,
// EXPRESS_IXSCAN and friends without a key pattern yield nothing.
func PlanIndexes(summary string) [][]ingest.IndexKey {
	var out [][]ingest.IndexKey
	for _, m := range planIndexRE.FindAllStringSubmatch(summary, -1) {
		var keys []ingest.IndexKey
		for _, part := range strings.Split(m[1], ", ") {
			path, val, ok := strings.Cut(part, ": ")
			if !ok {
				keys = nil
				break
			}
			k := ingest.IndexKey{Path: path}
			if n, err := strconv.Atoi(val); err == nil {
				k.Dir = max(min(n, 1), -1)
			} else {
				k.Type = strings.Trim(val, `"`)
			}
			keys = append(keys, k)
		}
		if keys != nil {
			out = append(out, keys)
		}
	}
	return out
}

// InferIndexes builds the existing-index map from the plans the shapes used,
// plus _id on every collection. Use it when there is no connection to list
// indexes: it only knows indexes that some query used.
// An index a collated query used has that query's collation.
func InferIndexes(shapes []shape.Shape) map[string][]ingest.Index {
	out := map[string][]ingest.Index{}
	seen := map[string]bool{}
	addIndex := func(ns string, keys []ingest.IndexKey, collation string) {
		k := ns + ingest.KeysString(keys) + collation
		if !seen[k] {
			seen[k] = true
			out[ns] = append(out[ns], ingest.Index{Keys: keys, Collation: collation})
		}
	}
	for _, s := range shapes {
		ns := s.DB + "." + s.Coll
		addIndex(ns, []ingest.IndexKey{{Path: "_id", Dir: 1}}, "")
		plans := make([]string, 0, len(s.Plans))
		for p := range s.Plans {
			plans = append(plans, p)
		}
		sort.Strings(plans)
		for _, p := range plans {
			for _, keys := range PlanIndexes(p) {
				addIndex(ns, keys, s.Collation)
			}
		}
	}
	return out
}
