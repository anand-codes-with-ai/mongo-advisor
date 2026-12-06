package report

import (
	"io"
	"strings"
)

// Script writes the recommendations as a mongosh script: create commands
// ready to run, drop commands commented out. Review it before running:
//
//	mongosh "$MONGODB_URI" mongo-advisor.js
func Script(w io.Writer, in Input) error {
	b := &strings.Builder{}
	b.WriteString("// mongo-advisor index changes. Review before running: building an index on a\n" +
		"// large collection takes time and I/O (use rolling builds on replica sets),\n" +
		"// and every index slows writes to its collection.\n")
	if recs := in.Result.Recommendations; len(recs) > 0 {
		b.WriteString("\n// Create\n")
		writeCreates(b, recs)
	}
	if in.Indexes != nil {
		if drops := dropList(in.Indexes); len(drops) > 0 {
			b.WriteString("\n// Drop (commented out: hide first, watch for slower queries, then drop)\n")
			writeDrops(b, drops)
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}
