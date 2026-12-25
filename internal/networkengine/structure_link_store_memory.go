package networkengine

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/config"
)

var _ StructureLinkStore = (*MemoryStructureLinkStore)(nil)

// MemoryStructureLinkStore is an in-memory StructureLinkStore.
type MemoryStructureLinkStore struct {
	mu sync.RWMutex
	// links holds each plan structure's links, oldest first. The last is active.
	links map[config.PlanStructureID][]StructureLink
}

// NewMemoryStructureLinkStore returns an empty in-memory store.
func NewMemoryStructureLinkStore() *MemoryStructureLinkStore {
	return &MemoryStructureLinkStore{links: map[config.PlanStructureID][]StructureLink{}}
}

// Link implements StructureLinkStore.
func (s *MemoryStructureLinkStore) Link(ctx context.Context, l NewStructureLink) (StructureLink, error) {
	link, _, err := prepareLink(l)
	if err != nil {
		return StructureLink{}, fmt.Errorf("link plan structure %q: %w", l.PlanID, err)
	}
	if err := ctx.Err(); err != nil {
		return StructureLink{}, fmt.Errorf("link plan structure %s: %w", l.PlanID, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if links := s.links[l.PlanID]; len(links) > 0 {
		return existingLink(cloneLink(links[len(links)-1]), link)
	}
	link.ID, link.LinkedAt = uuid.New(), time.Now().Truncate(time.Microsecond)
	s.links[l.PlanID] = []StructureLink{link}
	return cloneLink(link), nil
}

// ReplaceLink implements StructureLinkStore.
func (s *MemoryStructureLinkStore) ReplaceLink(ctx context.Context, r LinkReplacement) (StructureLink, error) {
	link, _, err := prepareReplacement(r)
	if err != nil {
		return StructureLink{}, fmt.Errorf("replace the link of plan structure %q: %w", r.PlanID, err)
	}
	if err := ctx.Err(); err != nil {
		return StructureLink{}, fmt.Errorf("replace the link of plan structure %s: %w", r.PlanID, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	links := s.links[r.PlanID]
	if len(links) == 0 {
		return StructureLink{}, &LinkNotFoundError{PlanID: r.PlanID}
	}
	current := &links[len(links)-1]
	if current.SavedID != r.Expected {
		return StructureLink{}, &LinkChangedError{Expected: r.Expected, Current: cloneLink(*current)}
	}
	now, replaced := time.Now().Truncate(time.Microsecond), current.ID
	current.EndedAt = &now
	link.ID, link.Replaces, link.LinkedAt = uuid.New(), &replaced, now
	s.links[r.PlanID] = append(links, link)
	return cloneLink(link), nil
}

// ActiveLinks implements StructureLinkStore.
func (s *MemoryStructureLinkStore) ActiveLinks(ctx context.Context, ids []config.PlanStructureID) (map[config.PlanStructureID]StructureLink, error) {
	if _, err := planStructureUUIDs(ids); err != nil {
		return nil, fmt.Errorf("read active links: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("read active links: %w", err)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	active := make(map[config.PlanStructureID]StructureLink, len(ids))
	for _, id := range ids {
		if links := s.links[id]; len(links) > 0 {
			active[id] = cloneLink(links[len(links)-1])
		}
	}
	return active, nil
}

// LinkHistory implements StructureLinkStore.
func (s *MemoryStructureLinkStore) LinkHistory(ctx context.Context, id config.PlanStructureID) ([]StructureLink, error) {
	if _, err := planStructureUUID(id); err != nil {
		return nil, fmt.Errorf("read link history: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("read link history of plan structure %s: %w", id, err)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	history := make([]StructureLink, 0, len(s.links[id]))
	for _, link := range s.links[id] {
		history = append(history, cloneLink(link))
	}
	return history, nil
}

// cloneLink returns a copy of l that shares no pointer with it.
func cloneLink(l StructureLink) StructureLink {
	if l.Replaces != nil {
		replaces := *l.Replaces
		l.Replaces = &replaces
	}
	if l.EndedAt != nil {
		ended := *l.EndedAt
		l.EndedAt = &ended
	}
	return l
}
