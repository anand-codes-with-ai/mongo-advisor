package ingest

import (
	"context"
	"fmt"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// profileDoc holds the system.profile fields we use. Names differ from the
// log (millis vs durationMillis).
// https://www.mongodb.com/docs/manual/reference/database-profiler/
type profileDoc struct {
	Op                 string        `bson:"op"`
	NS                 string        `bson:"ns"`
	TS                 time.Time     `bson:"ts"`
	Command            bson.D        `bson:"command"`
	OriginatingCommand bson.D        `bson:"originatingCommand"`
	PlanSummary        string        `bson:"planSummary"`
	KeysExamined       int64         `bson:"keysExamined"`
	DocsExamined       int64         `bson:"docsExamined"`
	NReturned          int64         `bson:"nreturned"`
	NMatched           int64         `bson:"nMatched"`
	NDeleted           int64         `bson:"ndeleted"`
	HasSortStage       bool          `bson:"hasSortStage"`
	Millis             int64         `bson:"millis"`
	QueryHash          string        `bson:"queryHash"`
	PlanCacheShapeHash string        `bson:"planCacheShapeHash"`
	ErrCode            int           `bson:"errCode"`
	ResolvedViews      bson.RawValue `bson:"resolvedViews"` // set for views and time-series collections
}

// DecodeProfile turns one system.profile document into an Op. It returns
// false, counting the reason in st, if the document cannot be used.
func DecodeProfile(raw bson.Raw, st *Stats) (Op, bool) {
	st.Records++
	var p profileDoc
	if err := bson.Unmarshal(raw, &p); err != nil {
		st.skip("undecodable profile document")
		return Op{}, false
	}
	db, coll, ok := splitNS(p.NS)
	if !ok {
		st.skip(nsReason(p.NS))
		return Op{}, false
	}
	if p.ErrCode != 0 {
		st.skip("failed operation")
		return Op{}, false
	}
	if p.ResolvedViews.Type != 0 {
		st.skip(viewReason)
		return Op{}, false
	}
	cmd := p.Command
	op := Op{
		Source:       "profile",
		Time:         p.TS,
		DB:           db,
		Coll:         coll,
		KeysExamined: p.KeysExamined,
		DocsExamined: p.DocsExamined,
		NReturned:    p.NReturned,
		Millis:       p.Millis,
		PlanSummary:  p.PlanSummary,
		HasSortStage: p.HasSortStage,
		QueryHash:    p.PlanCacheShapeHash,
	}
	if op.QueryHash == "" {
		op.QueryHash = p.QueryHash
	}
	if strings.EqualFold(p.Op, "getmore") {
		op.GetMore = true
		cmd = p.OriginatingCommand
	}
	// Commands over 50KB are replaced by {$truncated: <summary>, comment: ...}.
	if len(cmd) > 0 && cmd[0].Key == "$truncated" {
		st.skip("truncated command")
		return Op{}, false
	}
	if reason := fromCommand(&op, cmd); reason != "" {
		if reason == errInsert {
			st.insert(db, coll)
		} else {
			st.skip(reason)
		}
		return Op{}, false
	}
	written(&op, p.NMatched, p.NDeleted)
	st.Used++
	return op, true
}

// ProfileStatus describes the profiler on one database and what was read.
type ProfileStatus struct {
	DB          string
	Level       int
	SlowMS      int
	SampleRate  float64
	Entries     int    // documents read from system.profile
	LevelError  string // why the level could not be read; Level is -1 then
	First, Last time.Time
}

// ReadProfile reads system.profile from dbs, or, if dbs is empty, from every
// user database with profiling enabled, calling emit for each usable Op.
// system.profile is per node: this only sees operations run on the node the
// client talks to.
func ReadProfile(ctx context.Context, client *mongo.Client, dbs []string, st *Stats, emit func(Op)) ([]ProfileStatus, error) {
	explicit := len(dbs) > 0
	if !explicit {
		names, err := client.ListDatabaseNames(ctx, bson.D{})
		if err != nil {
			return nil, fmt.Errorf("list databases: %w", err)
		}
		for _, n := range names {
			if _, _, ok := splitNS(n + ".x"); ok {
				dbs = append(dbs, n)
			}
		}
	}

	var statuses []ProfileStatus
	for _, name := range dbs {
		db := client.Database(name)
		var level struct {
			Was        int     `bson:"was"`
			SlowMS     int     `bson:"slowms"`
			SampleRate float64 `bson:"sampleRate"`
		}
		ps := ProfileStatus{DB: name}
		// Reading the level may need more privileges than reading
		// system.profile (clusterMonitor allows the latter). Do not fail on it.
		if err := db.RunCommand(ctx, bson.D{{Key: "profile", Value: -1}}).Decode(&level); err != nil {
			ps.Level, ps.LevelError = -1, err.Error()
			if !explicit {
				n, err := db.Collection("system.profile").EstimatedDocumentCount(ctx)
				if err != nil || n == 0 {
					continue // cannot tell if profiling is on, and nothing to read
				}
			}
		} else {
			if level.Was == 0 && !explicit {
				continue
			}
			ps.Level, ps.SlowMS, ps.SampleRate = level.Was, level.SlowMS, level.SampleRate
		}

		filter := bson.D{{Key: "op", Value: bson.D{{Key: "$in", Value: bson.A{"query", "command", "getmore", "update", "remove", "bulkWrite", "insert"}}}}}
		cur, err := db.Collection("system.profile").Find(ctx, filter)
		if err != nil {
			return nil, fmt.Errorf("read %s.system.profile: %w", name, err)
		}
		for cur.Next(ctx) {
			ps.Entries++
			op, ok := DecodeProfile(cur.Current, st)
			if !ok {
				continue
			}
			if ps.First.IsZero() || op.Time.Before(ps.First) {
				ps.First = op.Time
			}
			if op.Time.After(ps.Last) {
				ps.Last = op.Time
			}
			emit(op)
		}
		err = cur.Err()
		_ = cur.Close(ctx)
		if err != nil {
			return nil, fmt.Errorf("read %s.system.profile: %w", name, err)
		}
		statuses = append(statuses, ps)
	}
	return statuses, nil
}
