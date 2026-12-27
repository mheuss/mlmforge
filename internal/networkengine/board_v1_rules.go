package networkengine

import (
	"context"
	"errors"
	"slices"
)

// oldestBoard seats everyone on the oldest board with room.
type oldestBoard struct{}

func (oldestBoard) Prepare(context.Context, []string, SponsorLines) error { return nil }

func (oldestBoard) ChooseBoard(_ context.Context, person string, boards *boardDraft, _ SponsorLines) (*draftBoard, error) {
	return boards.oldestWithRoom(person), nil
}

// sponsorBoard seats a person with the nearest person above them who holds a
// seat, or on the oldest board with room when that person's boards have none.
type sponsorBoard struct{}

func (sponsorBoard) Prepare(ctx context.Context, people []string, lines SponsorLines) error {
	_, err := lines.LinesOf(ctx, people...)
	return err
}

func (sponsorBoard) ChooseBoard(ctx context.Context, person string, boards *boardDraft, lines SponsorLines) (*draftBoard, error) {
	found, err := lines.LinesOf(ctx, person)
	if err != nil {
		return nil, err
	}
	for sponsor, err := range found[0].Above {
		if err != nil {
			return nil, err
		}
		held := boards.boardsOf(sponsor)
		if len(held) == 0 {
			continue
		}
		if i := slices.IndexFunc(held, func(b *draftBoard) bool { return boards.hasRoomFor(b, person) }); i >= 0 {
			return held[i], nil
		}
		break
	}
	return boards.oldestWithRoom(person), nil
}

// splitUnderTheTop gives each person directly below the top a board, with everyone under them in the same order.
func splitUnderTheTop(people []string, width int) [][]string {
	boards := make([][]string, width)
	for i := 1; i < len(people); i++ {
		top := i
		for top > width {
			top = (top - 1) / width
		}
		boards[top-1] = append(boards[top-1], people[i])
	}
	return boards
}

// keepTheLastBoard refuses to dissolve the only board.
func keepTheLastBoard(boards int) error {
	if boards > 1 {
		return nil
	}
	return refusedAs(RefusalLastBoard, errors.New("the structure's last board cannot be dissolved"))
}

// seatEveryone seats all of a dissolved board's people, in seat order.
func seatEveryone(former []string) []string { return former }
