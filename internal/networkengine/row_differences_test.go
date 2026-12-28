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
		{Rebuilt: "new"}, {Stored: "old", Rebuilt: "new"}, {Rebuilt: "newer"}, {Stored: "gone"}, {Stored: "gone too"},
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
