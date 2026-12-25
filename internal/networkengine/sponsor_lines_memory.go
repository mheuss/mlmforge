package networkengine

import (
	"context"
	"slices"
)

// memorySponsorRows reads a copy of a tree's rows, taken on the first read.
type memorySponsorRows struct {
	store  *MemoryTreeStore
	treeID string
	latest map[string]TreeNodeRow
}

// newMemorySponsorLines returns the sponsor lines of a unilevel tree.
func newMemorySponsorLines(store *MemoryTreeStore, treeID string, recorded RecordedSponsors) SponsorLines {
	return newCachedSponsorLines(&memorySponsorRows{store: store, treeID: uuidKey(treeID)}, recorded)
}

func (s *memorySponsorRows) readUp(ctx context.Context, people, known []string) ([]sponsorRow, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.latest == nil {
		s.latest = map[string]TreeNodeRow{}
		for _, n := range s.store.nodes {
			if n.TreeID != s.treeID || n.RejectedByEventID != nil {
				continue
			}
			if held, found := s.latest[n.UserID]; !found || n.PlacedVersion > held.PlacedVersion {
				n.SponsorID = copyPointer(n.SponsorID)
				s.latest[n.UserID] = n
			}
		}
	}
	var rows []sponsorRow
	read := map[string]bool{}
	for _, id := range known {
		read[id] = true
	}
	for climb := slices.Clone(people); len(climb) > 0; climb = climb[1:] {
		n, found := s.latest[climb[0]]
		if !found || read[n.UserID] {
			continue
		}
		read[n.UserID] = true
		row := sponsorRow{userID: n.UserID, inTree: n.RemovedAt == nil}
		if n.Depth > 0 && n.SponsorID != nil {
			row.sponsorID = *n.SponsorID
			climb = append(climb, row.sponsorID)
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func (s *memorySponsorRows) close(context.Context) {}
