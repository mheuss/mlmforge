package networkengine

// Refusal codes for board plan requests.
const (
	RefusalBoardFull              RefusalCode = "board_full"
	RefusalBoardNotFound          RefusalCode = "board_not_found"
	RefusalChangeTooLarge         RefusalCode = "change_too_large"
	RefusalLastBoard              RefusalCode = "last_board"
	RefusalNoFullBoard            RefusalCode = "no_full_board"
	RefusalPersonAlreadyOnBoard   RefusalCode = "person_already_on_board"
	RefusalPersonNotInSponsorTree RefusalCode = "person_not_in_sponsor_tree"
	RefusalPersonNotOnBoard       RefusalCode = "person_not_on_board"
)
