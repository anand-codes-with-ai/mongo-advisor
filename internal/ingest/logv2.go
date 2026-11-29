package ingest

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// slowQueryID is the logv2 id of "Slow query" messages.
// https://www.mongodb.com/docs/manual/reference/log-messages/
const slowQueryID = 51803

var slowQueryMarker = []byte(`"id":51803`)

type logLine struct {
	T         time.Time `bson:"t"`
	ID        int       `bson:"id"`
	Attr      logAttr   `bson:"attr"`
	Truncated bson.Raw  `bson:"truncated"`
}

type logAttr struct {
	NS                 string        `bson:"ns"`
	Command            bson.RawValue `bson:"command"` // usually a document; "unrecognized" for unknown commands
	OriginatingCommand bson.D        `bson:"originatingCommand"`
	PlanSummary        string        `bson:"planSummary"`
	KeysExamined       int64         `bson:"keysExamined"`
	DocsExamined       int64         `bson:"docsExamined"`
	NReturned          int64         `bson:"nreturned"`
	HasSortStage       bool          `bson:"hasSortStage"`
	DurationMillis     int64         `bson:"durationMillis"`
	QueryHash          string        `bson:"queryHash"`
	PlanCacheShapeHash string        `bson:"planCacheShapeHash"`
	ErrCode            int           `bson:"errCode"`
}

// OpenLog opens a log file, transparently decompressing names ending in .gz.
func OpenLog(path string) (io.ReadCloser, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if !strings.HasSuffix(path, ".gz") {
		return f, nil
	}
	zr, err := gzip.NewReader(f)
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return struct {
		io.Reader
		io.Closer
	}{zr, f}, nil
}

// ReadLog parses logv2 (JSON, MongoDB 4.4+) lines and returns the slow find and
// aggregate operations on user collections. Other lines are ignored; slow
// queries that cannot be used are counted in st.Skipped.
func ReadLog(r io.Reader, st *Stats) ([]Op, error) {
	br := bufio.NewReaderSize(r, 1<<20)
	var ops []Op
	for {
		line, err := br.ReadBytes('\n') // no line-length limit
		if len(line) > 0 && bytes.Contains(line, slowQueryMarker) {
			if op, ok := parseSlowQuery(line, st); ok {
				ops = append(ops, op)
			}
		}
		if errors.Is(err, io.EOF) {
			return ops, nil
		}
		if err != nil {
			return ops, err
		}
	}
}

func parseSlowQuery(line []byte, st *Stats) (Op, bool) {
	var l logLine
	if err := bson.UnmarshalExtJSON(bytes.TrimSpace(line), false, &l); err != nil {
		st.Records++
		st.skip("unparseable line")
		return Op{}, false
	}
	if l.ID != slowQueryID {
		return Op{}, false // marker matched inside some other message
	}
	st.Records++
	a := l.Attr
	db, coll, ok := splitNS(a.NS)
	if !ok {
		st.skip("internal namespace")
		return Op{}, false
	}
	if l.Truncated != nil {
		st.skip("truncated command")
		return Op{}, false
	}
	if a.ErrCode != 0 {
		st.skip("failed operation")
		return Op{}, false
	}
	cmd, ok := a.Command.DocumentOK()
	if !ok {
		st.skip("non-document command")
		return Op{}, false
	}
	var cmdD bson.D
	if err := bson.Unmarshal(cmd, &cmdD); err != nil {
		st.skip("unparseable line")
		return Op{}, false
	}

	op := Op{
		Source:       "log",
		Time:         l.T,
		DB:           db,
		Coll:         coll,
		KeysExamined: a.KeysExamined,
		DocsExamined: a.DocsExamined,
		NReturned:    a.NReturned,
		Millis:       a.DurationMillis,
		PlanSummary:  a.PlanSummary,
		HasSortStage: a.HasSortStage,
		QueryHash:    a.PlanCacheShapeHash,
	}
	if op.QueryHash == "" {
		op.QueryHash = a.QueryHash
	}
	if len(cmdD) > 0 && cmdD[0].Key == "getMore" {
		op.GetMore = true
		cmdD = a.OriginatingCommand
	}
	if reason := fromCommand(&op, cmdD); reason != "" {
		st.skip(reason)
		return Op{}, false
	}
	st.Used++
	return op, true
}
