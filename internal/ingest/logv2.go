package ingest

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"sync"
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
	NMatched           int64         `bson:"nMatched"`
	NDeleted           int64         `bson:"ndeleted"`
	HasSortStage       bool          `bson:"hasSortStage"`
	DurationMillis     int64         `bson:"durationMillis"`
	QueryHash          string        `bson:"queryHash"`
	PlanCacheShapeHash string        `bson:"planCacheShapeHash"`
	ErrCode            int           `bson:"errCode"`
	ResolvedViews      bson.RawValue `bson:"resolvedViews"` // set for views and time-series collections
}

// OpenLog opens a log file, or stdin for "-", decompressing gzip (by its
// magic bytes, so rotated .gz files and piped archives both work).
func OpenLog(path string) (io.ReadCloser, error) {
	var f io.ReadCloser = os.Stdin
	if path != "-" {
		var err error
		if f, err = os.Open(path); err != nil {
			return nil, err
		}
	}
	br := bufio.NewReaderSize(f, 1<<20)
	if magic, _ := br.Peek(2); len(magic) < 2 || magic[0] != 0x1f || magic[1] != 0x8b {
		return struct {
			io.Reader
			io.Closer
		}{br, f}, nil
	}
	zr, err := gzip.NewReader(br)
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return struct {
		io.Reader
		io.Closer
	}{zr, f}, nil
}

// ReadLog parses logv2 (JSON, MongoDB 4.4+) lines and calls emit for each slow
// find or aggregate on a user collection. Other lines are ignored; slow
// queries that cannot be used are counted in st.Skipped.
//
// It streams, so memory does not grow with the log size, and decodes lines on
// all CPUs (decoding is the bottleneck). emit is only called from the calling
// goroutine, in no particular order.
func ReadLog(r io.Reader, st *Stats, emit func(Op)) error {
	workers := runtime.GOMAXPROCS(0)
	batches := make(chan [][]byte, workers)
	results := make(chan []Op, workers)
	stats := make([]Stats, workers)

	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(ws *Stats) {
			defer wg.Done()
			for batch := range batches {
				ops := make([]Op, 0, len(batch))
				for _, line := range batch {
					if op, ok := parseSlowQuery(line, ws); ok {
						ops = append(ops, op)
					}
				}
				results <- ops
			}
		}(&stats[i])
	}
	readErr := make(chan error, 1)
	go func() {
		readErr <- readSlowLines(r, batches)
		close(batches)
		wg.Wait()
		close(results)
	}()

	for ops := range results {
		for _, op := range ops {
			emit(op)
		}
	}
	for i := range stats {
		st.merge(stats[i])
	}
	return <-readErr
}

// readSlowLines sends copies of the lines that may be slow queries, in
// batches of about 1MB.
func readSlowLines(r io.Reader, out chan<- [][]byte) error {
	const batchBytes = 1 << 20
	br := bufio.NewReaderSize(r, 1<<20)
	var batch [][]byte
	size := 0
	for {
		line, err := br.ReadSlice('\n')
		var long []byte
		for errors.Is(err, bufio.ErrBufferFull) { // line longer than the buffer
			long = append(long, line...)
			line, err = br.ReadSlice('\n')
		}
		if long != nil {
			line = append(long, line...)
		}
		if bytes.Contains(line, slowQueryMarker) {
			batch = append(batch, append([]byte(nil), line...)) // ReadSlice reuses its buffer
			size += len(line)
			if size >= batchBytes {
				out <- batch
				batch, size = nil, 0
			}
		}
		if err != nil {
			if len(batch) > 0 {
				out <- batch
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func parseSlowQuery(line []byte, st *Stats) (Op, bool) {
	// Tolerate a prefix before the JSON, as `kubectl logs --timestamps` or
	// `docker logs -t` add.
	if i := bytes.IndexByte(line, '{'); i > 0 {
		line = line[i:]
	}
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
		st.skip(nsReason(a.NS))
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
	if a.ResolvedViews.Type != 0 {
		st.skip(viewReason)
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
		if reason == errInsert {
			st.insert(db, coll)
		} else {
			st.skip(reason)
		}
		return Op{}, false
	}
	written(&op, a.NMatched, a.NDeleted)
	st.Used++
	return op, true
}
