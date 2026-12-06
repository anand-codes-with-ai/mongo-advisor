// Package ingest reads executed operations from mongod logv2 slow-query lines
// and system.profile into one source-independent record.
package ingest

import (
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// Op is one executed query: a find or aggregate (or a getMore continuing
// one), an update or delete statement, a findAndModify, count or distinct.
type Op struct {
	Source  string // "log" or "profile"
	Time    time.Time
	DB      string
	Coll    string
	Cmd     string // find, aggregate, update, delete, findAndModify, count, distinct; for a getMore, the originating command
	GetMore bool

	Filter      bson.D // all but aggregate
	Sort        bson.D // find, findAndModify, update/delete when given
	Pipeline    bson.A // aggregate only
	DistinctKey string // distinct only

	Collation string // CollationKey of the command's collation; "" for none
	Hint      bool   // the command forces an index

	KeysExamined int64
	DocsExamined int64
	NReturned    int64 // for update and delete: documents matched / deleted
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
	Inserts map[string]int // "db.coll" -> insert commands, for write load only
}

func (s *Stats) insert(db, coll string) {
	if s.Inserts == nil {
		s.Inserts = map[string]int{}
	}
	s.Inserts[db+"."+coll]++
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
	for ns, n := range o.Inserts {
		if s.Inserts == nil {
			s.Inserts = map[string]int{}
		}
		s.Inserts[ns] += n
	}
}

// viewReason is the skip reason for queries on views and time-series
// collections: indexes go on the underlying collection, and the logged filter
// is not what runs there.
const viewReason = "view or time-series collection"

// nsReason is the skip reason for a namespace splitNS rejects. Write batch
// commands are logged on db.$cmd; their statements are logged on their own.
func nsReason(ns string) string {
	db, coll, _ := strings.Cut(ns, ".")
	if db != "admin" && db != "config" && db != "local" && strings.HasPrefix(coll, "$cmd") {
		return "command namespace ($cmd)"
	}
	return "internal namespace"
}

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

// errInsert is fromCommand's reason for an insert: not a query, but counted
// as write load.
const errInsert = "insert"

// fromCommand fills Cmd, Filter, Sort, Pipeline and DistinctKey from a
// command document. It returns a skip reason if the command is not supported.
//
// Writes are logged and profiled once per statement: an update statement
// {q, u, multi, upsert} or delete statement {q, limit}, and from 8.0 bulkWrite
// statements {update: <nsIndex>, filter, updateMods} / {delete: <nsIndex>,
// filter}. The batch command ({update: "coll", updates: [...]}) is logged too,
// on db.$cmd, and skipped as an internal namespace.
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
	filter := func(key string) {
		op.Filter, _ = lookup(cmd, key).(bson.D)
		op.Sort, _ = lookup(cmd, "sort").(bson.D)
	}
	switch op.Cmd {
	case "find":
		filter("filter")
	case "aggregate":
		op.Pipeline, _ = lookup(cmd, "pipeline").(bson.A)
	case "q": // update or delete statement
		op.Cmd = "delete"
		if lookup(cmd, "u") != nil {
			op.Cmd = "update"
		}
		filter("q")
	case "update", "delete":
		if lookup(cmd, "filter") == nil {
			return "unsupported command " + op.Cmd
		}
		filter("filter") // bulkWrite statement
	case "findAndModify":
		filter("query")
	case "count":
		filter("query")
	case "distinct":
		filter("query")
		op.DistinctKey, _ = lookup(cmd, "key").(string)
	case "insert":
		return errInsert
	default:
		return "unsupported command " + op.Cmd
	}
	return ""
}

// written sets NReturned of an update or delete statement to the documents
// it matched or deleted: what an ideal index would read. findAndModify
// reports nreturned only from 8.0.
func written(op *Op, matched, deleted int64) {
	switch op.Cmd {
	case "update":
		op.NReturned = matched
	case "delete":
		op.NReturned = deleted
	case "findAndModify":
		if op.NReturned == 0 {
			op.NReturned = max(matched, deleted)
		}
	}
}

func lookup(d bson.D, key string) any {
	for _, e := range d {
		if e.Key == key {
			return e.Value
		}
	}
	return nil
}
