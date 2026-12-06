package analyze

import (
	"fmt"
	"time"

	"github.com/anand-codes-with-ai/mongo-advisor/internal/ingest"
)

// RedundantIndex is an index whose keys are a prefix of another index.
type RedundantIndex struct {
	DB, Coll  string
	Index     ingest.Index
	CoveredBy ingest.Index // the longer index; for a recommendation, its keys
	// ByRecommendation is the 1-based rank of the recommendation that would
	// make it redundant once created, or 0 if an existing index covers it.
	ByRecommendation int
}

// IdleIndex is an index no member used during its observation window.
type IdleIndex struct {
	DB, Coll string
	Index    ingest.Index
	Usage    []ingest.MemberUsage
	Window   time.Duration // shortest observation window across members
}

// KeptIndex is an index that looks unused but must not be dropped for that.
type KeptIndex struct {
	DB, Coll string
	Index    ingest.Index
	Reason   string
}

// IndexFindings is the review of existing indexes.
type IndexFindings struct {
	Members   []ingest.Member
	Complete  bool          // every data-bearing member was read
	MinWindow time.Duration // the threshold used

	Redundant     []RedundantIndex
	Unused        []IdleIndex // window >= MinWindow
	NotEnoughData []IdleIndex // no use seen, but the window is too short
	Kept          []KeptIndex
}

// ReviewIndexes finds redundant and unused indexes. now is the time the stats
// were read; recs are the pending recommendations, checked as covering indexes.
func ReviewIndexes(stats ingest.IndexStats, recs []Recommendation, now time.Time, opts Options) IndexFindings {
	f := IndexFindings{Members: stats.Members, Complete: stats.Complete(), MinWindow: opts.MinWindow}
	readMembers := 0
	for _, m := range stats.Members {
		if m.Err == "" {
			readMembers++
		}
	}

	byColl := map[string][]ingest.IndexUsage{}
	var order []string
	for _, u := range stats.Indexes {
		ns := u.DB + "." + u.Coll
		if _, ok := byColl[ns]; !ok {
			order = append(order, ns)
		}
		byColl[ns] = append(byColl[ns], u)
	}

	for _, ns := range order {
		coll := byColl[ns]
		for _, a := range coll {
			if r, ok := redundant(a, coll, recs); ok {
				f.Redundant = append(f.Redundant, r)
			}
			if !f.Complete || isID(a.Index) || a.Building || len(a.Usage) != readMembers {
				continue // only an index seen on every member can be judged
			}
			idle := true
			window := time.Duration(-1)
			for _, m := range a.Usage {
				if m.Ops > 0 {
					idle = false
				}
				if w := now.Sub(m.Since); window < 0 || w < window {
					window = w
				}
			}
			if !idle {
				continue
			}
			switch {
			case a.Unique:
				f.Kept = append(f.Kept, KeptIndex{a.DB, a.Coll, a.Index, "no reads, but it enforces uniqueness"})
			case a.TTL:
				f.Kept = append(f.Kept, KeptIndex{a.DB, a.Coll, a.Index, "TTL index: its deletes are not counted as use"})
			case window < opts.MinWindow:
				f.NotEnoughData = append(f.NotEnoughData, IdleIndex{a.DB, a.Coll, a.Index, a.Usage, window})
			default:
				f.Unused = append(f.Unused, IdleIndex{a.DB, a.Coll, a.Index, a.Usage, window})
			}
		}
	}
	f.Redundant, f.Kept = resolveConflicts(f)
	return f
}

// resolveConflicts handles a used index A that is a prefix of an idle index
// B: dropping A as redundant and B as unused would leave A's queries with no
// index. Keep A (it is the one in use) and let B be dropped as unused.
func resolveConflicts(f IndexFindings) ([]RedundantIndex, []KeptIndex) {
	idle := map[string]bool{}
	for _, list := range [][]IdleIndex{f.Unused, f.NotEnoughData} {
		for _, i := range list {
			idle[i.DB+"."+i.Coll+"."+i.Index.Name] = true
		}
	}
	kept := f.Kept
	var redundant []RedundantIndex
	for _, r := range f.Redundant {
		ns := r.DB + "." + r.Coll + "."
		if r.ByRecommendation == 0 && idle[ns+r.CoveredBy.Name] && !idle[ns+r.Index.Name] {
			kept = append(kept, KeptIndex{r.DB, r.Coll, r.Index,
				fmt.Sprintf("prefix of %s, but that index is the unused one: keep this, drop that", r.CoveredBy.Name)})
			continue
		}
		redundant = append(redundant, r)
	}
	return redundant, kept
}

// redundant reports whether a's keys are a prefix of another index on the same
// collection (same or all-reversed directions), existing indexes first, then
// pending recommendations.
func redundant(a ingest.IndexUsage, coll []ingest.IndexUsage, recs []Recommendation) (RedundantIndex, bool) {
	if isID(a.Index) || a.Unique || a.TTL || a.Partial || a.Hidden || !a.Btree() {
		return RedundantIndex{}, false
	}
	def := ""
	for _, b := range coll {
		if isID(b.Index) {
			def = b.Collation
		}
	}
	for _, b := range coll {
		if b.Name == a.Name || !b.Btree() || b.Hidden || b.Partial || b.Collation != a.Collation || (b.Sparse && !a.Sparse) {
			continue
		}
		if isPrefix(a.Keys, b.Keys) {
			return RedundantIndex{DB: a.DB, Coll: a.Coll, Index: a.Index, CoveredBy: b.Index}, true
		}
	}
	for i, r := range recs {
		rc := r.Collation
		if rc == "" {
			rc = def
		}
		if r.DB == a.DB && r.Coll == a.Coll && rc == a.Collation && isPrefix(a.Keys, r.Keys) {
			return RedundantIndex{DB: a.DB, Coll: a.Coll, Index: a.Index,
				CoveredBy: ingest.Index{Keys: r.Keys}, ByRecommendation: i + 1}, true
		}
	}
	return RedundantIndex{}, false
}

// isPrefix reports whether a is a strict prefix of b, with every direction the
// same or every direction reversed.
func isPrefix(a, b []ingest.IndexKey) bool {
	if len(a) >= len(b) {
		return false
	}
	same, reversed := true, true
	for i, k := range a {
		if k.Path != b[i].Path {
			return false
		}
		same = same && k.Dir == b[i].Dir
		reversed = reversed && k.Dir == -b[i].Dir
	}
	return same || reversed
}

func isID(ix ingest.Index) bool {
	return ix.Name == "_id_" || (len(ix.Keys) == 1 && ix.Keys[0].Path == "_id")
}

// FormatWindow renders a window in days and hours, e.g. "6d 23h".
func FormatWindow(d time.Duration) string {
	h := int64(d / time.Hour)
	if h < 24 {
		return d.Round(time.Second).String()
	}
	return fmt.Sprintf("%dd %dh", h/24, h%24)
}
