package report

import (
	"encoding/json"
	"io"
	"time"

	"github.com/anand-codes-with-ai/mongo-advisor/internal/analyze"
	"github.com/anand-codes-with-ai/mongo-advisor/internal/ingest"
)

// SchemaVersion changes when the JSON output changes incompatibly.
const SchemaVersion = 1

// The JSON types below are the public output format, kept separate from the
// internal types so those can change freely. Lists are never null.

type jsonReport struct {
	SchemaVersion      int                  `json:"schema_version"`
	Input              jsonInput            `json:"input"`
	Recommendations    []jsonRecommendation `json:"recommendations"`
	AlreadyIndexed     []jsonAlreadyIndexed `json:"already_indexed"`
	Unsupported        []jsonUnsupported    `json:"unsupported"`
	EfficientShapes    int                  `json:"efficient_shapes"`
	IndexReview        *jsonReview          `json:"index_review"` // null when skipped
	IndexReviewSkipped string               `json:"index_review_skipped,omitempty"`
}

type jsonInput struct {
	Sources     []string       `json:"sources"`
	IndexSource string         `json:"index_source"`
	First       *time.Time     `json:"first_seen"` // null when no operations
	Last        *time.Time     `json:"last_seen"`
	Operations  int            `json:"operations"`
	Records     int            `json:"records"`
	Shapes      int            `json:"shapes"`
	Dropped     int64          `json:"not_analyzed_over_max_shapes"`
	Inserts     int            `json:"insert_commands"` // write load only
	Skipped     map[string]int `json:"skipped"`
	Profilers   []jsonProfiler `json:"profilers"`
	Options     jsonOptions    `json:"options"`
}

type jsonProfiler struct {
	DB         string  `json:"db"`
	Level      int     `json:"level"`
	SlowMS     int     `json:"slowms"`
	SampleRate float64 `json:"sample_rate"`
	Entries    int     `json:"entries"`
	LevelError string  `json:"level_error,omitempty"` // level is -1 when set
}

type jsonOptions struct {
	MinWaste         int64 `json:"min_waste"`
	MinWindowSeconds int64 `json:"min_window_seconds"`
}

// jsonKey is one index key. Keys are a list, not an object, because their
// order matters and JSON object order is not guaranteed to consumers.
type jsonKey struct {
	Field     string `json:"field"`
	Direction int    `json:"direction,omitempty"` // 1 or -1 for btree keys
	Type      string `json:"type,omitempty"`      // "text", "hashed", ... otherwise
}

type jsonIndex struct {
	Name   string    `json:"name,omitempty"`
	Keys   []jsonKey `json:"keys"`
	Unique bool      `json:"unique,omitempty"`
	Hidden bool      `json:"hidden,omitempty"`
}

type jsonRecommendation struct {
	Rank          int             `json:"rank"`
	DB            string          `json:"db"`
	Collection    string          `json:"collection"`
	Keys          []jsonKey       `json:"keys"`
	Collation     json.RawMessage `json:"collation,omitempty"` // as for createIndex; absent: collection default
	Impact        int64           `json:"impact"`
	Executions    int64           `json:"executions"`
	Examined      int64           `json:"examined"`
	Returned      int64           `json:"returned"`
	Reasons       []string        `json:"reasons"`
	Plans         []string        `json:"current_plans"`
	Shapes        []string        `json:"shapes"`
	Notes         []string        `json:"notes"`
	CreateCommand string          `json:"create_command"`
}

type jsonAlreadyIndexed struct {
	Shape       string    `json:"shape"`
	Index       jsonIndex `json:"index"`
	WastedReads int64     `json:"wasted_reads"`
	Reason      string    `json:"reason"`
}

type jsonUnsupported struct {
	Shape       string `json:"shape"`
	Executions  int64  `json:"executions"`
	WastedReads int64  `json:"wasted_reads"`
}

type jsonReview struct {
	Members          []jsonMember    `json:"members"`
	Complete         bool            `json:"complete"`
	MinWindowSeconds int64           `json:"min_window_seconds"`
	Redundant        []jsonRedundant `json:"redundant"`
	Unused           []jsonIdle      `json:"unused"`
	NotEnoughData    []jsonIdle      `json:"not_enough_data"`
	Kept             []jsonKept      `json:"kept"`
	Drops            []jsonDrop      `json:"drops"`
}

type jsonMember struct {
	Host  string `json:"host"` // empty for a standalone
	State string `json:"state"`
	Error string `json:"error,omitempty"`
}

type jsonRedundant struct {
	DB               string    `json:"db"`
	Collection       string    `json:"collection"`
	Index            jsonIndex `json:"index"`
	CoveredBy        jsonIndex `json:"covered_by"`
	ByRecommendation int       `json:"by_recommendation,omitempty"` // rank, when the cover is a recommendation
}

type jsonIdle struct {
	DB            string      `json:"db"`
	Collection    string      `json:"collection"`
	Index         jsonIndex   `json:"index"`
	WindowSeconds int64       `json:"window_seconds"`
	Usage         []jsonUsage `json:"usage"`
}

type jsonUsage struct {
	Host  string    `json:"host"`
	Ops   int64     `json:"ops"`
	Since time.Time `json:"since"`
}

type jsonKept struct {
	DB         string    `json:"db"`
	Collection string    `json:"collection"`
	Index      jsonIndex `json:"index"`
	Reason     string    `json:"reason"`
}

type jsonDrop struct {
	DB          string `json:"db"`
	Collection  string `json:"collection"`
	Index       string `json:"index"`
	Why         string `json:"why"`
	HideCommand string `json:"hide_command,omitempty"` // empty if already hidden
	DropCommand string `json:"drop_command"`
}

// JSON writes the report as indented JSON.
func JSON(w io.Writer, in Input) error {
	r := in.Result
	out := jsonReport{
		SchemaVersion: SchemaVersion,
		Input: jsonInput{
			Sources:     orEmpty(in.Sources),
			IndexSource: in.IndexSource,
			Operations:  in.Stats.Used,
			Records:     in.Stats.Records,
			Shapes:      len(in.Shapes),
			Dropped:     in.Dropped,
			Inserts:     inserts(in.Stats),
			Skipped:     map[string]int{},
			Profilers:   []jsonProfiler{},
			Options:     jsonOptions{in.Options.MinWaste, int64(in.Options.MinWindow / time.Second)},
		},
		Recommendations:    []jsonRecommendation{},
		AlreadyIndexed:     []jsonAlreadyIndexed{},
		Unsupported:        []jsonUnsupported{},
		EfficientShapes:    r.Efficient,
		IndexReviewSkipped: in.IndexReviewNote,
	}
	if first, last := window(in.Shapes); !first.IsZero() {
		first, last = first.UTC(), last.UTC()
		out.Input.First, out.Input.Last = &first, &last
	}
	for k, v := range in.Stats.Skipped {
		out.Input.Skipped[k] = v
	}
	for _, p := range in.Profiles {
		out.Input.Profilers = append(out.Input.Profilers, jsonProfiler{p.DB, p.Level, p.SlowMS, p.SampleRate, p.Entries, p.LevelError})
	}
	for i, rec := range r.Recommendations {
		var coll json.RawMessage
		if rec.Collation != "" {
			coll = json.RawMessage(rec.Collation)
		}
		out.Recommendations = append(out.Recommendations, jsonRecommendation{
			Collation: coll,
			Rank:      i + 1, DB: rec.DB, Collection: rec.Coll, Keys: jsonKeys(rec.Keys),
			Impact: rec.Impact, Executions: rec.Executions, Examined: rec.Examined, Returned: rec.Returned,
			Reasons: orEmpty(rec.Reasons), Plans: orEmpty(rec.Plans), Shapes: orEmpty(rec.Shapes), Notes: orEmpty(rec.Notes),
			CreateCommand: createCommand(rec),
		})
	}
	for _, a := range r.AlreadyIndexed {
		out.AlreadyIndexed = append(out.AlreadyIndexed, jsonAlreadyIndexed{a.Shape.Key, jsonIx(a.Index), a.Waste, a.Reason})
	}
	for _, s := range r.Unsupported {
		out.Unsupported = append(out.Unsupported, jsonUnsupported{s.Key, s.Count, analyze.Waste(s)})
	}
	if f := in.Indexes; f != nil {
		out.IndexReview = review(f)
	}

	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

func review(f *analyze.IndexFindings) *jsonReview {
	rv := &jsonReview{
		Members: []jsonMember{}, Complete: f.Complete, MinWindowSeconds: int64(f.MinWindow / time.Second),
		Redundant: []jsonRedundant{}, Unused: []jsonIdle{}, NotEnoughData: []jsonIdle{},
		Kept: []jsonKept{}, Drops: []jsonDrop{},
	}
	for _, m := range f.Members {
		rv.Members = append(rv.Members, jsonMember{m.Host, m.State, m.Err})
	}
	for _, r := range f.Redundant {
		rv.Redundant = append(rv.Redundant, jsonRedundant{r.DB, r.Coll, jsonIx(r.Index), jsonIx(r.CoveredBy), r.ByRecommendation})
	}
	idle := func(list []analyze.IdleIndex) []jsonIdle {
		out := []jsonIdle{}
		for _, i := range list {
			usage := []jsonUsage{}
			for _, u := range i.Usage {
				usage = append(usage, jsonUsage{u.Host, u.Ops, u.Since.UTC()})
			}
			out = append(out, jsonIdle{i.DB, i.Coll, jsonIx(i.Index), int64(i.Window / time.Second), usage})
		}
		return out
	}
	rv.Unused, rv.NotEnoughData = idle(f.Unused), idle(f.NotEnoughData)
	for _, k := range f.Kept {
		rv.Kept = append(rv.Kept, jsonKept{k.DB, k.Coll, jsonIx(k.Index), k.Reason})
	}
	for _, d := range dropList(f) {
		jd := jsonDrop{DB: d.db, Collection: d.coll, Index: d.ix.Name, Why: d.why,
			DropCommand: indexCommand(d.db, d.coll, "dropIndex", d.ix.Name)}
		if !d.ix.Hidden {
			jd.HideCommand = indexCommand(d.db, d.coll, "hideIndex", d.ix.Name)
		}
		rv.Drops = append(rv.Drops, jd)
	}
	return rv
}

func jsonKeys(keys []ingest.IndexKey) []jsonKey {
	out := make([]jsonKey, len(keys))
	for i, k := range keys {
		out[i] = jsonKey{k.Path, k.Dir, k.Type}
	}
	return out
}

func jsonIx(ix ingest.Index) jsonIndex {
	return jsonIndex{Name: ix.Name, Keys: jsonKeys(ix.Keys), Unique: ix.Unique, Hidden: ix.Hidden}
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
