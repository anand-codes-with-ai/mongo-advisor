// Package ingest reads executed operations from mongod logv2 slow-query lines
// and system.profile into one source-independent record.
package ingest

import (
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// Op is one executed find or aggregate (or a getMore continuing one).
type Op struct {
	Source  string // "log" or "profile"
	Time    time.Time
	DB      string
	Coll    string
	Cmd     string // "find" or "aggregate"; for a getMore, the originating command
	GetMore bool

	Filter   bson.D // find only
	Sort     bson.D // find only
	Pipeline bson.A // aggregate only

	Collation string // CollationKey of the command's collation; "" for none
	Hint      bool   // the command forces an index

	KeysExamined int64
	DocsExamined int64
	NReturned    int64
	Millis       int64
	PlanSummary  string
	HasSortStage bool
	QueryHash    string // planCacheShapeHash (8.0+), else queryHash
}

// Stats counts what a reader saw and why it skipped records.
type Stats struct {
	Records int            // slow-query log lines or profile documents examined
	Used    int            // records turned into an Op
	Skipped map[string]int // reason -> count
}

func (s *Stats) skip(reason string) {
	if s.Skipped == nil {
		s.Skipped = map[string]int{}
	}
	s.Skipped[reason]++
}

func (s *Stats) merge(o Stats) {
	s.Records += o.Records
	s.Used += o.Used
	for r, n := range o.Skipped {
		if s.Skipped == nil {
			s.Skipped = map[string]int{}
		}
		s.Skipped[r] += n
	}
}

// viewReason is the skip reason for queries on views and time-series
// collections: indexes go on the underlying collection, and the logged filter
// is not what runs there.
const viewReason = "view or time-series collection"

// splitNS splits "db.coll" and reports whether it is a user collection.
func splitNS(ns string) (db, coll string, ok bool) {
	db, coll, found := strings.Cut(ns, ".")
	if !found || db == "" || coll == "" {
		return "", "", false
	}
	switch db {
	case "admin", "config", "local":
		return "", "", false
	}
	if strings.HasPrefix(coll, "system.") || strings.HasPrefix(coll, "$cmd") {
		return "", "", false
	}
	return db, coll, true
}

// fromCommand fills Cmd, Filter, Sort and Pipeline from a find or aggregate
// command document. It returns a skip reason if the command is not supported.
func fromCommand(op *Op, cmd bson.D) string {
	if len(cmd) == 0 {
		return "empty command"
	}
	op.Cmd = cmd[0].Key
	coll, _ := lookup(cmd, "collation").(bson.D)
	op.Collation = CollationKey(coll)
	switch h := lookup(cmd, "hint").(type) {
	case nil:
	case bson.D:
		op.Hint = len(h) > 0
	default:
		op.Hint = h != ""
	}
	switch op.Cmd {
	case "find":
		op.Filter, _ = lookup(cmd, "filter").(bson.D)
		op.Sort, _ = lookup(cmd, "sort").(bson.D)
	case "aggregate":
		op.Pipeline, _ = lookup(cmd, "pipeline").(bson.A)
	default:
		return "unsupported command " + op.Cmd
	}
	return ""
}

func lookup(d bson.D, key string) any {
	for _, e := range d {
		if e.Key == key {
			return e.Value
		}
	}
	return nil
}
