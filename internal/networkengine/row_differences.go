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
	Listed    []RowDifference // the first of these rows, extra ones first, at most maxListedDifferences
}

// Total returns how many rows differ.
func (d TableDifferences) Total() int { return d.Missing + d.Extra + d.Different }

func (d *TableDifferences) list(r RowDifference) {
	if len(d.Listed) < maxListedDifferences {
		d.Listed = append(d.Listed, r)
	}
}

// keyedRow is one row as JSON, with its key. Keys are unique within one table's rows.
type keyedRow struct {
	Key string
	Row string
}

// compareTable returns how the stored rows of table differ from the rebuilt
// ones. It lists the extra rows first, then the different ones, then the missing ones.
func compareTable(table string, stored, rebuilt []keyedRow) TableDifferences {
	d := TableDifferences{Table: table}
	unmatched := make(map[string]string, len(rebuilt))
	for _, r := range rebuilt {
		unmatched[r.Key] = r.Row
	}
	var different []RowDifference
	for _, r := range stored {
		row, found := unmatched[r.Key]
		delete(unmatched, r.Key)
		if !found {
			d.Extra++
			d.list(RowDifference{Stored: r.Row})
		} else if row != r.Row {
			different = append(different, RowDifference{Stored: r.Row, Rebuilt: row})
		}
	}
	d.Different = len(different)
	for _, r := range different {
		d.list(r)
	}
	for _, r := range rebuilt {
		if _, missing := unmatched[r.Key]; missing {
			d.Missing++
			d.list(RowDifference{Rebuilt: r.Row})
		}
	}
	return d
}
