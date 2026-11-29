package ingest

import (
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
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
	ops, err := ReadLog(f, &st)
	if err != nil {
		t.Fatal(err)
	}
	return ops, st
}

func TestReadLogFixtures(t *testing.T) {
	for _, v := range versions {
		t.Run(v, func(t *testing.T) {
			ops, st := readFixture(t, v)
			// 6 workload scenarios + X_ejson + U_or + G_getmore find and 2 getMores.
			if len(ops) != 11 || st.Used != 11 {
				t.Fatalf("got %d ops (Used %d), want 11; skipped %v", len(ops), st.Used, st.Skipped)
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

			var getMores int
			for _, op := range ops {
				if op.Source != "log" || op.DB != "advisor_test" || op.Time.IsZero() || op.QueryHash == "" {
					t.Errorf("incomplete op: %+v", op)
				}
				if op.GetMore {
					getMores++
					if op.Cmd != "find" || op.Filter == nil {
						t.Errorf("getMore did not take originatingCommand: %+v", op)
					}
				}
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
	ops, err := ReadLog(bytes.NewBufferString(in), &st)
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
	ops, err := ReadLog(f, &st)
	if err != nil || len(ops) != 11 {
		t.Fatalf("gzip: %d ops, err %v", len(ops), err)
	}
}
