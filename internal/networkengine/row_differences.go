package networkengine

// maxListedDifferences is how many differing rows are listed for one table.
const maxListedDifferences = 20

// RowDifference is one row that differs, as JSON. Stored is empty for a row
// that was missing. Rebuilt is empty for a row that was extra.
type RowDifference struct {
	Stored  string
	Rebuilt string
}

// TableDifferences is how the rows one table stored for a structure differ from
// the rows its events give.
type TableDifferences struct {
	Table     string
	Missing   int             // rows the events give and the table did not hold
	Extra     int             // rows the table held and the events do not give
	Different int             // rows in both, with another value in some column
	Listed    []RowDifference // the first of these rows, at most maxListedDifferences
}

// Total returns how many rows differ.
func (d TableDifferences) Total() int { return d.Missing + d.Extra + d.Different }

func (d *TableDifferences) list(r RowDifference) {
	if len(d.Listed) < maxListedDifferences {
		d.Listed = append(d.Listed, r)
	}
}

// keyedRow is one row as JSON, with its key.
type keyedRow struct {
	Key string
	Row string
}

// compareTable returns how the stored rows of table differ from the rebuilt ones.
func compareTable(table string, stored, rebuilt []keyedRow) TableDifferences {
	d := TableDifferences{Table: table}
	unmatched := make(map[string]string, len(stored))
	for _, r := range stored {
		unmatched[r.Key] = r.Row
	}
	for _, r := range rebuilt {
		row, found := unmatched[r.Key]
		delete(unmatched, r.Key)
		if !found {
			d.Missing++
			d.list(RowDifference{Rebuilt: r.Row})
		} else if row != r.Row {
			d.Different++
			d.list(RowDifference{Stored: row, Rebuilt: r.Row})
		}
	}
	for _, r := range stored {
		if _, extra := unmatched[r.Key]; extra {
			d.Extra++
			d.list(RowDifference{Stored: r.Row})
		}
	}
	return d
}
