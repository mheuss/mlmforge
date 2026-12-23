package main

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/mlmforge/mlmforge/internal/operations"
	"github.com/mlmforge/mlmforge/internal/platform"
)

// caseSubscriberName is the name the subscriber's progress is saved under. A
// new name starts again from the first saved event.
const caseSubscriberName = "operations-cases"

// caseEntryKinds maps each kind of notice to the case entry that records it.
var caseEntryKinds = map[networkengine.NoticeKind]operations.CaseEntryKind{
	networkengine.NoticeTanked:  operations.EntryTanked,
	networkengine.NoticeRefused: operations.EntryRefused,
	networkengine.NoticePlaced:  operations.EntryPlaced,
	networkengine.NoticeDropped: operations.EntryDropped,
	networkengine.NoticeUndone:  operations.EntryUndone,
}

// newCaseSubscriber builds the subscriber that opens and closes cases from tree and refusal events.
func newCaseSubscriber(pool *pgxpool.Pool) platform.Subscriber {
	notices := networkengine.NewNoticeReader(platform.NewPostgresEventStore(pool), networkengine.NewPostgresTreeStore(pool))
	return caseSubscriber(notices, operations.NewPostgresCases(pool))
}

// noticeSource works out the notices of one stored event.
type noticeSource interface {
	Notices(ctx context.Context, e platform.Event) ([]networkengine.Notice, error)
}

// caseSubscriber hands each event's notices to cases.
func caseSubscriber(source noticeSource, cases operations.CaseManager) platform.Subscriber {
	return platform.Subscriber{
		Name:       caseSubscriberName,
		Categories: networkengine.NoticeCategories(),
		Handle: func(ctx context.Context, e platform.Event) error {
			notices, err := source.Notices(ctx, e)
			if err != nil {
				return err
			}
			for _, n := range notices {
				notice, err := caseNotice(n)
				if err != nil {
					return err
				}
				if err := cases.Handle(ctx, notice); err != nil {
					return err
				}
			}
			return nil
		},
	}
}

// caseNotice returns n as Operations takes it.
func caseNotice(n networkengine.Notice) (operations.CaseNotice, error) {
	kind, ok := caseEntryKinds[n.Kind]
	if !ok {
		return operations.CaseNotice{}, fmt.Errorf("event %s gives a notice of kind %q, which no case entry records", n.EventID, n.Kind)
	}
	out := operations.CaseNotice{Kind: kind, TreeID: n.TreeID, UserID: n.UserID, SponsorID: n.SponsorID, Code: n.Code,
		EnrolledAt: n.EnrolledAt, Since: n.Since, Reason: n.Reason, EventID: n.EventID, EventPosition: n.EventPosition,
		EventAt: n.EventAt, UndoneEventID: n.UndoneEventID}
	if n.Actor != nil {
		actor := operations.CaseActor(*n.Actor)
		out.Actor = &actor
	}
	return out, nil
}
