package networkengine

// Refusal codes for board plan requests.
const (
	RefusalBoardFull              RefusalCode = "board_full"
	RefusalBoardNotFound          RefusalCode = "board_not_found"
	RefusalChangeTooLarge         RefusalCode = "change_too_large"
	RefusalLastBoard              RefusalCode = "last_board"
	RefusalNoFullBoard            RefusalCode = "no_full_board"
	RefusalPeriodNotEnded         RefusalCode = "period_not_ended"
	RefusalPersonAlreadyOnBoard   RefusalCode = "person_already_on_board"
	RefusalPersonNotInSponsorTree RefusalCode = "person_not_in_sponsor_tree"
	RefusalPersonNotOnBoard       RefusalCode = "person_not_on_board"
	RefusalBoardPlanAlreadyExists RefusalCode = "board_plan_already_exists"
	RefusalBoardPlanNotFound      RefusalCode = "board_plan_not_found"
	RefusalSponsorTreeNotFound    RefusalCode = "sponsor_tree_not_found"
	RefusalSponsorTreeWrongType   RefusalCode = "sponsor_tree_wrong_type"
)
