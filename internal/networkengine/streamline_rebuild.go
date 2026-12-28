package networkengine

import (
	"context"
	"fmt"

	"github.com/mlmforge/mlmforge/internal/platform"
)

// RebuildTables replaces the streamline's stored rows with the rows its saved
// events give, under its lock. When any row differs, report is given how each
// table differs, before anything is committed. Its error stops the rebuild.
// report must not be nil.
func (w *StreamlineWriter) RebuildTables(ctx context.Context, structureID string, report func([]TableDifferences) error) (RebuildResult, error) {
	// The created event never changes, so it is safe to read before the lock.
	id, created, err := w.creation(ctx, structureID)
	if err != nil {
		return RebuildResult{}, rebuildFailure(streamlineNoun, structureID, err)
	}
	result, err := w.rebuild(ctx, structureRebuild[StreamlineSettings, *StreamlineRows]{
		id:    id,
		shape: created.settings(),
		replaceRows: func(ctx context.Context, r rowReplacement[*StreamlineRows]) (bool, error) {
			return w.store.RebuildRows(ctx, StreamlineRebuild{
				StructureID: id.String(),
				Settings:    created.settings(),
				CreatedAt:   created.CreatedAt,
				Version:     r.version,
				Refill: func(ctx context.Context, events platform.StreamReader, project ProjectSteps) error {
					return r.refill(ctx, events, streamlineRefill{project: project})
				},
				Check:  r.check,
				Report: report,
			})
		},
	})
	return result, rebuildFailure(streamlineNoun, id.String(), err)
}

// streamlineRefill stores the rows of one streamline's events. It makes no
// engine call.
type streamlineRefill struct {
	streamlineReplay
	project ProjectSteps
}

var _ replayKind = streamlineRefill{}

func (s streamlineRefill) apply(ctx context.Context, r *replayer, ev platform.Event) error {
	if ev.Type == EventTypeStreamlineCreated {
		return nil
	}
	changed, err := readStreamlineChanged(ev)
	if err != nil {
		return r.failEvent(ev, err)
	}
	if err := s.project(ctx, changed.Steps, ev.Version); err != nil {
		return r.failEvent(ev, fmt.Errorf("store its rows: %w", err))
	}
	return nil
}
