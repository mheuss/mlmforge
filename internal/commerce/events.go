package commerce

import (
	"time"

	"github.com/mlmforge/mlmforge/internal/dec"
)

// --- Commerce Domain Events ---
// Each carries enough data for consumers to react without calling back
// into Commerce.

// The order types.
const (
	OrderTypeSignup   = "signup"
	OrderTypeStore    = "store"
	OrderTypeAutoship = "autoship"
)

// OrderCompleted is emitted when payment for an order succeeds.
type OrderCompleted struct {
	OrderID     string // The number the shop gave the order. Another shop can use the same one
	ShopID      string // The system that sold the order. Always required, and always spelled the same way, capitals included
	UserID      string // The distributor whose volume the order counts in. On a customer's order, not the buyer
	CustomerID  string // The customer who bought it. Empty when the distributor did
	MarketID    string
	OrderType   string // One of the order types
	Items       []OrderItem
	Total       dec.Amount
	Currency    string
	CompletedAt time.Time // When payment succeeded
}

// OrderItem is a line item in an order event.
type OrderItem struct {
	ProductID string
	Quantity  int
	Price     dec.Amount // For one unit
	Currency  string
	CVPoints  dec.Amount // For one unit
}

// OrderRefunded is emitted when a voluntary refund is processed.
type OrderRefunded struct {
	RefundID     string // The ID the shop gave the refund. Another shop can use the same one
	OrderID      string
	ShopID       string       // The shop that sold the order, spelled as on the order
	UserID       string       // The distributor on the saved order. Empty when the sender doesn't name one
	RefundAmount dec.Amount   // 0 when units came back and no money was given back
	Currency     string       // The order's currency
	Items        []RefundItem // Empty when only money was given back
	Reason       string       // Free text. Put no personal data in it
	RefundedAt   time.Time    // When the shop made the refund
}

// RefundItem is a line of the order in a refund event.
type RefundItem struct {
	Line      int // The line's number on the order, counted from 1
	ProductID string
	Quantity  int        // Units refunded. 0 when the buyer kept the product
	Amount    dec.Amount // For all units of the line
	CVPoints  dec.Amount // For one unit, from the saved order. 0 when the sender doesn't name it
}

// OrderChargedBack is emitted when the customer's bank initiates a dispute.
// Distinct from refund: involuntary, may involve fees, triggers account review.
type OrderChargedBack struct {
	OrderID          string
	ShopID           string     // The shop that sold the order, spelled as on the order
	UserID           string     // The distributor on the saved order. Empty when the sender doesn't name one
	ChargebackAmount dec.Amount // Set by the bank. It can be more than the order's total
	Currency         string     // The order's currency
	DisputeReason    string     // Free text. Put no personal data in it
	GatewayDisputeID string     // The ID the payment gateway gave the dispute. Unique within a shop
	ChargedBackAt    time.Time  // When the dispute was opened
}

// AutoshipCreated is emitted when a new autoship subscription is set up.
type AutoshipCreated struct {
	AutoshipID  string
	UserID      string
	Items       []AutoshipItem
	Frequency   string
	NextRunDate time.Time
}

// AutoshipProcessed is emitted when an autoship order is successfully
// charged and created.
type AutoshipProcessed struct {
	AutoshipID  string
	OrderID     string
	UserID      string
	Items       []AutoshipItem
	Total       dec.Amount
	Currency    string
	CVPoints    dec.Amount
	ProcessedAt time.Time
}

// AutoshipCancelled is emitted when an autoship subscription is terminated.
type AutoshipCancelled struct {
	AutoshipID  string
	UserID      string
	Reason      string
	CancelledAt time.Time
}

// AutoshipChargedBack is emitted when a bank disputes a recurring charge.
type AutoshipChargedBack struct {
	AutoshipID       string
	OrderID          string
	UserID           string
	ChargebackAmount dec.Amount
	Currency         string
	DisputeReason    string
	GatewayDisputeID string
	ChargedBackAt    time.Time
}
