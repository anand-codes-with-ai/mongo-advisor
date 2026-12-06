package ingest

import (
	"bufio"
	"os"
	"path/filepath"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// profileFixture decodes testdata/profile/profile-<version>.jsonl (mongosh
// EJSON.stringify output, one document per line) through DecodeProfile.
func profileFixture(t *testing.T, version string) ([]Op, Stats) {
	t.Helper()
	f, err := os.Open(filepath.Join("..", "..", "testdata", "profile", "profile-"+version+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var st Stats
	var ops []Op
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var raw bson.Raw
		if err := bson.UnmarshalExtJSON(sc.Bytes(), false, &raw); err != nil {
			t.Fatal(err)
		}
		if op, ok := DecodeProfile(raw, &st); ok {
			ops = append(ops, op)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return ops, st
}

func TestDecodeProfileFixtures(t *testing.T) {
	for _, v := range versions {
		t.Run(v, func(t *testing.T) {
			ops, st := profileFixture(t, v)
			if st.Records != 22 || len(ops) != 17 {
				t.Fatalf("records %d ops %d, want 22 and 17; skipped %v", st.Records, len(ops), st.Skipped)
			}
			if st.Skipped["view or time-series collection"] != 2 {
				t.Errorf("view skipped = %d, want 2", st.Skipped["view or time-series collection"])
			}
			for _, reason := range []string{"truncated command", "failed operation", "unsupported command insert"} {
				if st.Skipped[reason] != 1 {
					t.Errorf("skipped[%q] = %d, want 1", reason, st.Skipped[reason])
				}
			}
			var getMores, hints, collations int
			for _, op := range ops {
				if op.Hint {
					hints++
				}
				if op.Collation == `{"locale":"en","strength":2}` {
					collations++
				}
				if op.Source != "profile" || (op.DB != "advisor_test" && op.DB != "m6") || op.Time.IsZero() || op.QueryHash == "" {
					t.Errorf("incomplete op: %+v", op)
				}
				if op.GetMore {
					getMores++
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
