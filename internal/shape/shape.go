// Package shape normalizes operations into query shapes: what fields a query
// filters on (and how) and how it sorts, with the values removed. Shapes are
// our own fingerprint; server hashes (queryHash, planCacheShapeHash) differ
// across versions and say nothing about fields, so they are kept only as a
// cross-reference.
package shape

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/anand-codes-with-ai/mongo-advisor/internal/ingest"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// Class is how a filter uses a field, in the terms the ESR rule needs.
type Class string

const (
	Eq    Class = "eq"
	In    Class = "in"
	Range Class = "range"
	Other Class = "other" // $ne, $nin, $exists, $regex, ...: not used to pick index fields
)

// rank orders classes when one field has several predicates: the most
// index-useful one wins.
var rank = map[Class]int{Eq: 4, In: 3, Range: 2, Other: 1}

// Rank orders classes by how useful they are to an index (higher: more).
func (c Class) Rank() int { return rank[c] }

type Pred struct {
	Path  string
	Class Class
}

type SortKey struct {
	Path string
	Dir  int // 1 or -1
}

// Shape is a normalized query plus the execution stats of every Op with it.
type Shape struct {
	Key         string
	DB, Coll    string
	Cmd         string    // as ingest.Op.Cmd
	Preds       []Pred    // sorted by Path; for an $or, the predicates outside it
	Branches    [][]Pred  // $or branches, each sorted by Path; branches sorted by key
	Sort        []SortKey // in sort order
	Collation   string    // ingest.CollationKey; "" for none
	CountLike   bool      // returns a count, groups or distinct values, not the matched documents
	DistinctKey string    // distinct only: the field whose values it returns
	Unsupported string    // non-empty: why no index can be recommended
	Stats
}

type Stats struct {
	Count        int64 // executions; getMores are not counted here
	GetMores     int64
	KeysExamined int64 // including getMores
	DocsExamined int64
	NReturned    int64
	Millis       int64
	SortStages   int64 // executions with an in-memory sort
	Collscans    int64 // executions with planSummary COLLSCAN
	Plans        map[string]int64
	QueryHashes  map[string]int64
	First, Last  time.Time
}

// Normalize returns the shape of op, without stats.
func Normalize(op ingest.Op) Shape {
	s := Shape{DB: op.DB, Coll: op.Coll, Cmd: op.Cmd, Collation: op.Collation, DistinctKey: op.DistinctKey}
	s.CountLike = op.Cmd == "count" || op.Cmd == "distinct"
	filter, sortD := op.Filter, op.Sort
	if op.Cmd == "aggregate" {
		var reason string
		filter, sortD, s.CountLike, reason = leadingMatchSort(op.Pipeline)
		s.Unsupported = reason
	}
	if op.Hint && s.Unsupported == "" {
		s.Unsupported = "hint"
	}
	if s.Unsupported == "" {
		var ors []bson.A
		preds := map[string]Class{}
		s.Unsupported = collect(filter, preds, &ors)
		switch {
		case s.Unsupported != "":
		case len(ors) > 1:
			s.Unsupported = "more than one $or"
		case len(ors) == 1 && len(ors[0]) == 1: // a one-branch $or is a plain filter
			d, _ := ors[0][0].(bson.D)
			s.Unsupported = collect(d, preds, nil)
		case len(ors) == 1:
			s.Branches, s.Unsupported = branches(ors[0])
		}
		s.Preds = sorted(preds)
	}
	if s.Unsupported == "" {
		s.Sort, s.Unsupported = sortKeys(sortD)
	}
	if s.Unsupported != "" {
		s.Preds, s.Sort, s.Branches = nil, nil, nil
	}
	s.Key = key(s)
	return s
}

// Grouper accumulates ops into shapes as they stream in. Memory grows with
// the number of distinct shapes, not the number of ops.
type Grouper struct {
	// Max caps the number of shapes (0: no cap), so field names that embed
	// ids (attrs.user_123) cannot grow memory without bound. Ops of new
	// shapes past the cap are counted in Dropped, not analyzed.
	Max     int
	Dropped int64
	byKey   map[string]*Shape
}

// Add normalizes op and adds its stats to its shape.
func (g *Grouper) Add(op ingest.Op) {
	if g.byKey == nil {
		g.byKey = map[string]*Shape{}
	}
	n := Normalize(op)
	s, ok := g.byKey[n.Key]
	if !ok && g.Max > 0 && len(g.byKey) >= g.Max {
		g.Dropped++
		return
	}
	if !ok {
		n.Plans = map[string]int64{}
		n.QueryHashes = map[string]int64{}
		s = &n
		g.byKey[n.Key] = s
	}
	s.add(op)
}

// Shapes returns the accumulated shapes sorted by Key.
func (g *Grouper) Shapes() []Shape {
	out := make([]Shape, 0, len(g.byKey))
	for _, s := range g.byKey {
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

// Group is Grouper over a slice.
func Group(ops []ingest.Op) []Shape {
	var g Grouper
	for _, op := range ops {
		g.Add(op)
	}
	return g.Shapes()
}

func (s *Shape) add(op ingest.Op) {
	s.KeysExamined += op.KeysExamined
	s.DocsExamined += op.DocsExamined
	s.NReturned += op.NReturned
	s.Millis += op.Millis
	if op.GetMore {
		s.GetMores++
	} else {
		s.Count++
		if op.HasSortStage {
			s.SortStages++
		}
		if op.PlanSummary == "COLLSCAN" {
			s.Collscans++
		}
		if op.PlanSummary != "" {
			s.Plans[op.PlanSummary]++
		}
		if op.QueryHash != "" {
			s.QueryHashes[op.QueryHash]++
		}
	}
	if !op.Time.IsZero() {
		if s.First.IsZero() || op.Time.Before(s.First) {
			s.First = op.Time
		}
		if op.Time.After(s.Last) {
			s.Last = op.Time
		}
	}
}

// leadingMatchSort merges the $match stages at the start of a pipeline and the
// $sort right after them. countLike reports a $group or $count next, as in
// countDocuments: the pipeline returns counts, not the matched documents.
func leadingMatchSort(pipeline bson.A) (filter, sortD bson.D, countLike bool, unsupported string) {
	i := 0
	for ; i < len(pipeline); i++ {
		stage, ok := pipeline[i].(bson.D)
		if !ok || len(stage) != 1 || stage[0].Key != "$match" {
			break
		}
		m, ok := stage[0].Value.(bson.D)
		if !ok {
			return nil, nil, false, "malformed $match"
		}
		filter = append(filter, m...)
	}
	if i == 0 {
		return nil, nil, false, "pipeline does not start with $match"
	}
	next := func() string {
		if i < len(pipeline) {
			if stage, ok := pipeline[i].(bson.D); ok && len(stage) == 1 {
				return stage[0].Key
			}
		}
		return ""
	}
	if next() == "$sort" {
		sortD, _ = pipeline[i].(bson.D)[0].Value.(bson.D)
		i++
	}
	switch next() {
	case "$group", "$count":
		countLike = true
	}
	return filter, sortD, countLike, ""
}

func sorted(preds map[string]Class) []Pred {
	out := make([]Pred, 0, len(preds))
	for p, c := range preds {
		out = append(out, Pred{p, c})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// branches normalizes the clauses of an $or. Each must be a plain filter: an
// $or inside a branch is not supported.
func branches(clauses bson.A) ([][]Pred, string) {
	var out [][]Pred
	for _, c := range clauses {
		d, ok := c.(bson.D)
		if !ok {
			return nil, "malformed $or"
		}
		preds := map[string]Class{}
		if r := collect(d, preds, nil); r != "" {
			return nil, r
		}
		out = append(out, sorted(preds))
	}
	sort.Slice(out, func(i, j int) bool { return predsString(out[i]) < predsString(out[j]) })
	return out, ""
}

// collect adds each field's predicate class to preds and, if ors is not nil,
// the clauses of each $or to ors. A non-empty result is the reason the filter
// is unsupported.
func collect(filter bson.D, preds map[string]Class, ors *[]bson.A) string {
	for _, e := range filter {
		switch {
		case e.Key == "$and":
			clauses, ok := e.Value.(bson.A)
			if !ok {
				return "malformed $and"
			}
			for _, c := range clauses {
				d, ok := c.(bson.D)
				if !ok {
					return "malformed $and"
				}
				if r := collect(d, preds, ors); r != "" {
					return r
				}
			}
		case e.Key == "$or" && ors != nil:
			clauses, ok := e.Value.(bson.A)
			if !ok || len(clauses) == 0 {
				return "malformed $or"
			}
			*ors = append(*ors, clauses)
		case e.Key == "$or":
			return "nested $or"
		case e.Key == "$comment":
		case strings.HasPrefix(e.Key, "$"):
			return e.Key // $or, $nor, $expr, $text, $where, ...
		default:
			c := classify(e.Value)
			if old, ok := preds[e.Key]; !ok || rank[c] > rank[old] {
				preds[e.Key] = c
			}
		}
	}
	return ""
}

// classify maps a field's filter value to a Class. A document whose first key
// is an operator is an operator expression; anything else is an equality
// match (scalar, array, embedded document or null).
func classify(v any) Class {
	switch v := v.(type) {
	case bson.Regex:
		return regexClass(v.Pattern, v.Options)
	case bson.D:
		if len(v) == 0 || !strings.HasPrefix(v[0].Key, "$") {
			return Eq
		}
		best := Other
		for _, e := range v {
			c := Other
			switch e.Key {
			case "$eq":
				c = Eq
			case "$in":
				c = In
			case "$gt", "$gte", "$lt", "$lte":
				c = Range
			case "$regex":
				switch r := e.Value.(type) {
				case bson.Regex:
					c = regexClass(r.Pattern, r.Options)
				case string:
					opts, _ := lookup(v, "$options").(string)
					c = regexClass(r, opts)
				}
			}
			if rank[c] > rank[best] {
				best = c
			}
		}
		return best
	}
	return Eq
}

// regexClass is Range for a prefix regex such as /^abc/: MongoDB scans only
// the matching index range. A case-insensitive or multiline regex, or one not
// anchored at the start, may match anywhere: Other.
// https://www.mongodb.com/docs/manual/reference/operator/query/regex/#index-use
func regexClass(pattern, options string) Class {
	if strings.ContainsAny(options, "im") {
		return Other
	}
	if strings.HasPrefix(pattern, "^") || strings.HasPrefix(pattern, `\A`) {
		return Range
	}
	return Other
}

func lookup(d bson.D, key string) any {
	for _, e := range d {
		if e.Key == key {
			return e.Value
		}
	}
	return nil
}

func predsString(preds []Pred) string {
	var b strings.Builder
	b.WriteByte('{')
	for i, p := range preds {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, "%s:%s", p.Path, p.Class)
	}
	b.WriteByte('}')
	return b.String()
}

func sortKeys(d bson.D) ([]SortKey, string) {
	var keys []SortKey
	for _, e := range d {
		var dir int
		switch v := e.Value.(type) {
		case int:
			dir = v
		case int32:
			dir = int(v)
		case int64:
			dir = int(v)
		case float64:
			dir = int(v)
		}
		switch {
		case dir > 0:
			dir = 1
		case dir < 0:
			dir = -1
		default:
			return nil, "sort on " + e.Key + " is not 1/-1"
		}
		keys = append(keys, SortKey{e.Key, dir})
	}
	return keys, ""
}

// key renders a shape as a stable, readable fingerprint, for example
// "shop.orders find {status:eq,total:range} sort{createdAt:-1}".
func key(s Shape) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s.%s %s ", s.DB, s.Coll, s.Cmd)
	if s.Unsupported != "" {
		fmt.Fprintf(&b, "unsupported(%s)", s.Unsupported)
		return b.String()
	}
	b.WriteString(predsString(s.Preds))
	if len(s.Branches) > 0 {
		b.WriteString(" or[")
		for i, br := range s.Branches {
			if i > 0 {
				b.WriteByte('|')
			}
			b.WriteString(predsString(br))
		}
		b.WriteByte(']')
	}
	if len(s.Sort) > 0 {
		b.WriteString(" sort{")
		for i, k := range s.Sort {
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, "%s:%d", k.Path, k.Dir)
		}
		b.WriteByte('}')
	}
	if s.Collation != "" {
		fmt.Fprintf(&b, " collation%s", s.Collation)
	}
	if s.DistinctKey != "" {
		fmt.Fprintf(&b, " key{%s}", s.DistinctKey)
	}
	if s.CountLike && s.Cmd == "aggregate" {
		b.WriteString(" count")
	}
	return b.String()
}
