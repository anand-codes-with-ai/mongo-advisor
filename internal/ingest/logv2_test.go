package ingest

import (
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var versions = []string{"6.0", "7.0", "8.2"}

func readFixture(t *testing.T, version string) ([]Op, Stats) {
	t.Helper()
	f, err := OpenLog(filepath.Join("..", "..", "testdata", "logv2", "mongod-"+version+".log"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var st Stats
	var ops []Op
	err = ReadLog(f, &st, func(op Op) { ops = append(ops, op) })
	if err != nil {
		t.Fatal(err)
	}
	return ops, st
}

func TestReadLogFixtures(t *testing.T) {
	for _, v := range versions {
		t.Run(v, func(t *testing.T) {
			ops, st := readFixture(t, v)
			// 6 workload scenarios + X_ejson + U_or + G_getmore find and 2 getMores,
			// + 2 collation, 2 regex, hint and count (V_view, S_timeseries skipped).
			if len(ops) != 17 || st.Used != 17 {
				t.Fatalf("got %d ops (Used %d), want 17; skipped %v", len(ops), st.Used, st.Skipped)
			}
			if st.Skipped["view or time-series collection"] != 2 {
				t.Errorf("view skipped = %d, want 2", st.Skipped["view or time-series collection"])
			}
			if st.Skipped["truncated command"] != 1 {
				t.Errorf("truncated skipped = %d, want 1", st.Skipped["truncated command"])
			}
			if st.Skipped["unsupported command insert"] != 1 {
				t.Errorf("insert skipped = %d, want 1", st.Skipped["unsupported command insert"])
			}
			if st.Skipped["internal namespace"] == 0 {
				t.Error("admin namespace line was not skipped")
			}

			var getMores, hints, collations int
			for _, op := range ops {
				if op.Hint {
					hints++
				}
				if op.Collation == `{"locale":"en","strength":2}` {
					collations++
				}
				if op.Source != "log" || (op.DB != "advisor_test" && op.DB != "m6") || op.Time.IsZero() || op.QueryHash == "" {
					t.Errorf("incomplete op: %+v", op)
				}
				if op.GetMore {
					getMores++
					if op.Cmd != "find" || op.Filter == nil {
						t.Errorf("getMore did not take originatingCommand: %+v", op)
					}
				}
			}
			if hints != 1 || collations != 1 {
				t.Errorf("hint ops %d, collation ops %d, want 1 and 1", hints, collations)
			}
			if getMores != 2 {
				t.Errorf("getMores = %d, want 2", getMores)
			}
		})
	}
}

func TestReadLogSkipsNonSlowQueryLines(t *testing.T) {
	in := `not json at all
{"t":{"$date":"2026-01-01T00:00:00.000Z"},"s":"I","c":"NETWORK","id":22943,"ctx":"listener","msg":"Connection accepted","attr":{"note":"\"id\":51803"}}
`
	var st Stats
	var ops []Op
	err := ReadLog(bytes.NewBufferString(in), &st, func(op Op) { ops = append(ops, op) })
	if err != nil || len(ops) != 0 || st.Records != 0 {
		t.Fatalf("ops=%v st=%+v err=%v", ops, st, err)
	}
}

func TestOpenLogGzip(t *testing.T) {
	plain, err := os.ReadFile(filepath.Join("..", "..", "testdata", "logv2", "mongod-8.2.log"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "mongod.log.gz")
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write(plain)
	_ = zw.Close()
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := OpenLog(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var st Stats
	var ops []Op
	err = ReadLog(f, &st, func(op Op) { ops = append(ops, op) })
	if err != nil || len(ops) != 17 {
		t.Fatalf("gzip: %d ops, err %v", len(ops), err)
	}
}

// TestReadLogLongLine covers lines longer than the 1MB read buffer, and many
// lines (several batches across workers).
func TestReadLogLongLine(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "logv2", "mongod-8.2.log"))
	if err != nil {
		t.Fatal(err)
	}
	var slow []byte
	for _, l := range bytes.SplitAfter(data, []byte("\n")) {
		if bytes.Contains(l, []byte(`"comment":"A_missing_equality"`)) {
			slow = l
		}
	}
	long := bytes.Replace(slow, []byte(`"type":"command",`),
		[]byte(`"type":"command","pad":"`+strings.Repeat("x", 3<<20)+`",`), 1)
	if len(long) < 3<<20 {
		t.Fatal("fixture line not padded")
	}

	var in bytes.Buffer
	const copies = 5000
	for range copies {
		in.Write(slow)
	}
	in.Write(long)
	in.Write(bytes.TrimSuffix(slow, []byte("\n"))) // last line without newline

	var st Stats
	n := 0
	if err := ReadLog(&in, &st, func(Op) { n++ }); err != nil {
		t.Fatal(err)
	}
	if n != copies+2 || st.Used != n || st.Records != n {
		t.Fatalf("got %d ops, stats %+v; want %d", n, st, copies+2)
	}
}
