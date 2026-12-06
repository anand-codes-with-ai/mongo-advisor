package ingest

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// IndexKey is one field of an index key pattern.
type IndexKey struct {
	Path string
	Dir  int    // 1 or -1 for btree keys, 0 otherwise
	Type string // "" for btree, else "text", "hashed", "2dsphere", ...
}

// Index is an existing index, from listIndexes or inferred from a planSummary.
type Index struct {
	Name      string // empty when inferred from a planSummary
	Keys      []IndexKey
	Unique    bool
	Sparse    bool
	Partial   bool
	Collation string // CollationKey of its collation; "" for simple
	Hidden    bool
	TTL       bool // has expireAfterSeconds
}

// indexSpec is an index specification as listIndexes and $indexStats (spec)
// return it.
type indexSpec struct {
	Name                    string        `bson:"name"`
	Key                     bson.D        `bson:"key"`
	Unique                  bool          `bson:"unique"`
	Sparse                  bool          `bson:"sparse"`
	Hidden                  bool          `bson:"hidden"`
	PartialFilterExpression bson.Raw      `bson:"partialFilterExpression"`
	Collation               bson.D        `bson:"collation"`
	ExpireAfterSeconds      bson.RawValue `bson:"expireAfterSeconds"`
}

func (s indexSpec) index() Index {
	return Index{
		Name:      s.Name,
		Keys:      ParseKeys(s.Key),
		Unique:    s.Unique,
		Sparse:    s.Sparse,
		Partial:   s.PartialFilterExpression != nil,
		Collation: CollationKey(s.Collation),
		Hidden:    s.Hidden,
		TTL:       s.ExpireAfterSeconds.Type != 0,
	}
}

// collationDefaults are the collation fields listIndexes fills in when an
// index is created without them.
// https://www.mongodb.com/docs/manual/reference/collation/
var collationDefaults = map[string]any{
	"caseLevel": false, "caseFirst": "off", "strength": int64(3),
	"numericOrdering": false, "alternate": "non-ignorable",
	"maxVariable": "punct", "normalization": false, "backwards": false,
}

// CollationKey renders a collation document canonically, so the collation a
// query names compares equal to the expanded one listIndexes returns: fields
// at their default and "version" are dropped, numbers become integers and
// fields are sorted. It returns "" for no collation or the simple one.
//
// ponytail: global defaults only; a few locales (e.g. fr_CA backwards=true)
// have their own, so an explicit query collation for them will not match
// their index. Add a per-locale table if that shows up.
func CollationKey(d bson.D) string {
	var out bson.D
	for _, e := range d {
		v := e.Value
		switch n := v.(type) {
		case int32:
			v = int64(n)
		case float64:
			v = int64(n)
		}
		if e.Key == "version" || collationDefaults[e.Key] == v {
			continue
		}
		out = append(out, bson.E{Key: e.Key, Value: v})
	}
	if len(out) == 0 || (len(out) == 1 && out[0].Key == "locale" && out[0].Value == "simple") {
		return ""
	}
	slices.SortFunc(out, func(a, b bson.E) int { return strings.Compare(a.Key, b.Key) })
	j, err := bson.MarshalExtJSON(out, false, false)
	if err != nil {
		return fmt.Sprint(out)
	}
	return string(j)
}

// Btree reports whether every key is an ascending/descending key.
func (ix Index) Btree() bool {
	for _, k := range ix.Keys {
		if k.Dir == 0 {
			return false
		}
	}
	return len(ix.Keys) > 0
}

// KeysString renders a key pattern as in mongosh: { a: 1, b: -1 }.
func KeysString(keys []IndexKey) string {
	parts := make([]string, len(keys))
	for i, k := range keys {
		v := strconv.Itoa(k.Dir)
		if k.Dir == 0 {
			v = strconv.Quote(k.Type)
		}
		parts[i] = k.Path + ": " + v
	}
	return "{ " + strings.Join(parts, ", ") + " }"
}

// ParseKeys converts a key pattern document into IndexKeys.
func ParseKeys(d bson.D) []IndexKey {
	keys := make([]IndexKey, 0, len(d))
	for _, e := range d {
		k := IndexKey{Path: e.Key}
		switch v := e.Value.(type) {
		case int32:
			k.Dir = sign(int64(v))
		case int64:
			k.Dir = sign(v)
		case float64:
			k.Dir = sign(int64(v))
		case string:
			k.Type = v
		}
		if k.Dir == 0 && k.Type == "" {
			k.Type = fmt.Sprint(e.Value)
		}
		keys = append(keys, k)
	}
	return keys
}

func sign(n int64) int {
	switch {
	case n > 0:
		return 1
	case n < 0:
		return -1
	}
	return 0
}

// ListIndexes returns the indexes of db.coll.
// https://www.mongodb.com/docs/manual/reference/command/listIndexes/
func ListIndexes(ctx context.Context, client *mongo.Client, db, coll string) ([]Index, error) {
	cur, err := client.Database(db).Collection(coll).Indexes().List(ctx)
	if err != nil {
		return nil, fmt.Errorf("listIndexes %s.%s: %w", db, coll, err)
	}
	defer func() { _ = cur.Close(ctx) }()
	var out []Index
	for cur.Next(ctx) {
		var spec indexSpec
		if err := cur.Decode(&spec); err != nil {
			return nil, fmt.Errorf("listIndexes %s.%s: %w", db, coll, err)
		}
		out = append(out, spec.index())
	}
	return out, cur.Err()
}
