package ingest

import (
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestComplete(t *testing.T) {
	ok := IndexStats{Members: []Member{{Host: "a"}, {Host: "b"}}}
	if !ok.Complete() {
		t.Error("all members read: want complete")
	}
	if (IndexStats{Members: []Member{{Host: "a"}, {Host: "b", Err: "down"}}}).Complete() {
		t.Error("one member failed: want incomplete")
	}
	if (IndexStats{}).Complete() {
		t.Error("no members: want incomplete")
	}
}

func TestIndexSpecFlags(t *testing.T) {
	raw, err := bson.Marshal(bson.D{
		{Key: "name", Value: "t_1"},
		{Key: "key", Value: bson.D{{Key: "t", Value: int32(1)}}},
		{Key: "expireAfterSeconds", Value: int32(3600)},
		{Key: "hidden", Value: true},
		{Key: "partialFilterExpression", Value: bson.D{{Key: "a", Value: 1}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var s indexSpec
	if err := bson.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	ix := s.index()
	if !ix.TTL || !ix.Hidden || !ix.Partial || ix.Unique || ix.Collation || KeysString(ix.Keys) != "{ t: 1 }" {
		t.Errorf("flags wrong: %+v", ix)
	}

	var plain indexSpec
	raw, _ = bson.Marshal(bson.D{{Key: "name", Value: "a_1"}, {Key: "key", Value: bson.D{{Key: "a", Value: 1}}}})
	_ = bson.Unmarshal(raw, &plain)
	if p := plain.index(); p.TTL || p.Hidden || p.Partial {
		t.Errorf("plain index has flags: %+v", p)
	}
}
