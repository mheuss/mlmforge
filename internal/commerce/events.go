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
	OrderType   string // "signup", "store", "autoship"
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
	OrderID      string
	UserID       string
	RefundAmount dec.Amount
	Currency     string
	Items        []RefundItem
	Reason       string
	RefundedAt   time.Time
}

// RefundItem is a line item in a refund event.
type RefundItem struct {
	ProductID string
	Quantity  int
	Amount    dec.Amount
	CVPoints  dec.Amount
}

// OrderChargedBack is emitted when the customer's bank initiates a dispute.
// Distinct from refund: involuntary, may involve fees, triggers account review.
type OrderChargedBack struct {
	OrderID          string
	UserID           string
	ChargebackAmount dec.Amount
	Currency         string
	DisputeReason    string
	GatewayDisputeID string
	ChargedBackAt    time.Time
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
