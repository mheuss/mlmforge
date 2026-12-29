package networkengine

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCompareTable_CountsAndListsTheRowsThatDiffer(t *testing.T) {
	stored := []keyedRow{{"1", "same"}, {"2", "old"}, {"3", "gone"}, {"5", "gone too"}}
	rebuilt := []keyedRow{{"0", "new"}, {"1", "same"}, {"2", "new"}, {"4", "newer"}}

	assert.Equal(t, TableDifferences{Table: "t", Missing: 2, Extra: 2, Different: 1, Listed: []RowDifference{
		{Stored: "gone"}, {Stored: "gone too"}, {Stored: "old", Rebuilt: "new"}, {Rebuilt: "new"}, {Rebuilt: "newer"},
	}}, compareTable("t", stored, rebuilt))
	assert.Equal(t, TableDifferences{Table: "t"}, compareTable("t", stored, stored))
}

func TestCompareTable_ListsTheFirstTwentyRows(t *testing.T) {
	var rows []keyedRow
	for i := range 21 {
		rows = append(rows, keyedRow{fmt.Sprint(i), fmt.Sprint("row ", i)})
	}

	missing, extra := compareTable("t", nil, rows), compareTable("t", rows, nil)

	assert.Equal(t, []int{21, 21}, []int{missing.Missing, extra.Extra})
	assert.Len(t, missing.Listed, 20)
	assert.Equal(t, RowDifference{Rebuilt: "row 19"}, missing.Listed[19])
	assert.Len(t, extra.Listed, 20)
	assert.Equal(t, RowDifference{Stored: "row 19"}, extra.Listed[19])
}

func TestCompareTable_ListsWhatARebuildLosesFirst(t *testing.T) {
	var stored, rebuilt []keyedRow
	var want []RowDifference
	for i := range 9 {
		stored = append(stored, keyedRow{fmt.Sprint("changed ", i), "old"}, keyedRow{fmt.Sprint("extra ", i), "gone"})
		rebuilt = append(rebuilt, keyedRow{fmt.Sprint("missing ", i), "new"}, keyedRow{fmt.Sprint("changed ", i), "right"})
	}
	for range 9 {
		want = append(want, RowDifference{Stored: "gone"})
	}
	for range 9 {
		want = append(want, RowDifference{Stored: "old", Rebuilt: "right"})
	}
	want = append(want, RowDifference{Rebuilt: "new"}, RowDifference{Rebuilt: "new"})

	got := compareTable("t", stored, rebuilt)

	assert.Equal(t, TableDifferences{Table: "t", Missing: 9, Extra: 9, Different: 9, Listed: want}, got)
}
