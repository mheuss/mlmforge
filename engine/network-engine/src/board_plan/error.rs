/// Why a board plan could not be created.
#[derive(Debug, Clone, PartialEq, thiserror::Error)]
pub enum BoardPlanError {
    #[error("the first board id is the nil UUID")]
    NilBoardId,

    #[error("invalid dimensions {width}x{height}: {reason}")]
    InvalidDimensions {
        width: u8,
        height: u8,
        reason: String,
    },
}
