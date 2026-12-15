package networkengine

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckTankEntryDroppedShape_AcceptsAValidPayload(t *testing.T) {
	require.NoError(t, checkTankEntryDroppedShape(TankEntryDroppedPayload{
		TreeID: writerTree, UserID: writerChild, DroppedAt: writeTime}))
}

func TestCheckTankEntryDroppedShape_RefusesWhatTheConsumerCannotProject(t *testing.T) {
	cases := map[string]struct {
		edit func(*TankEntryDroppedPayload)
		want string
	}{
		"a nil user_id": {func(p *TankEntryDroppedPayload) { p.UserID = uuid.Nil.String() },
			"tank_entry_dropped in tree " + writerTree + " has the nil UUID as user_id"},
		"a user_id that is not canonical": {func(p *TankEntryDroppedPayload) { p.UserID = strings.ReplaceAll(writerChild, "-", "") },
			"tank_entry_dropped in tree " + writerTree + " has user_id \"" + strings.ReplaceAll(writerChild, "-", "") + "\", which is not a canonical UUID"},
		"a tree_id that is not a UUID": {func(p *TankEntryDroppedPayload) { p.TreeID = "t" },
			"tank_entry_dropped in tree t has tree_id \"t\", which is not a canonical UUID"},
		"a nil tree_id": {func(p *TankEntryDroppedPayload) { p.TreeID = uuid.Nil.String() },
			"tank_entry_dropped in tree " + uuid.Nil.String() + " has the nil UUID as tree_id"},
		"a zero dropped_at": {func(p *TankEntryDroppedPayload) { p.DroppedAt = time.Time{} },
			"tank_entry_dropped for " + writerChild + " in tree " + writerTree + " has a zero dropped_at"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			p := TankEntryDroppedPayload{TreeID: writerTree, UserID: writerChild, DroppedAt: writeTime}
			tc.edit(&p)

			assert.EqualError(t, checkTankEntryDroppedShape(p), tc.want)
		})
	}
}

func TestTreeEventTypeSets_NameTheTankDrop(t *testing.T) {
	assert.True(t, rejectableEventTypes[EventTypeTankEntryDropped], "rejectableEventTypes")
	assert.True(t, treeEventTypes[EventTypeTankEntryDropped], "treeEventTypes")
}
