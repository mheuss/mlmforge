package commerce

import (
	"context"
	"time"
)

// ProductCatalog provides read-only access to product data.
// Market-aware — products have regional pricing in local currency
// and currency-neutral CV points pre-assigned at configuration time.
// No cross-currency conversion — payment gateway handles that.
type ProductCatalog interface {
	GetProduct(ctx context.Context, productID string) (Product, error)
	ListProducts(ctx context.Context, filter ProductFilter) (ProductPage, error)
	GetCategories(ctx context.Context) ([]Category, error)
	GetProductsByCategory(ctx context.Context, categoryID string, filter ProductFilter) (ProductPage, error)
}

// AutoshipManager handles autoship subscription configuration.
// References shipping address (Identity) and payment method (Financial)
// by ID — Portals resolves them for display.
type AutoshipManager interface {
	GetForUser(ctx context.Context, userID string) (AutoshipConfig, error)
	UpdateItems(ctx context.Context, userID string, items []AutoshipItem) error
	UpdateSchedule(ctx context.Context, userID string, frequency string, nextRunDate time.Time) error
	Pause(ctx context.Context, userID string, resumeDate time.Time) error
	Cancel(ctx context.Context, userID string, reason string) error
}

// OrderStore keeps completed orders. A shop and the ID it gave an order name one
// order. An order never changes after it is saved.
type OrderStore interface {
	// Save stores a completed order. When the order is already saved with the
	// same content, it changes nothing and says so. When the content differs,
	// the error is an *OrderConflictError. When the order can't be saved as it
	// is, the error wraps an *OrderRefusedError.
	Save(ctx context.Context, order OrderCompleted) (SaveResult, error)

	// Check says whether an order is already saved with the same content. Its
	// errors are the ones Save returns. It writes nothing, so it can't find a
	// refusal that only a write causes.
	Check(ctx context.Context, order OrderCompleted) (alreadySaved bool, err error)

	// HasOrders says whether any order is saved for a shop. For a shop that no
	// order can have, the error wraps an *OrderRefusedError.
	HasOrders(ctx context.Context, shopID string) (bool, error)

	// Get returns one saved order. The error wraps ErrOrderNotFound when the shop
	// has no order with the ID. For a shop or an ID that no order can have, the
	// error wraps an *OrderRefusedError.
	Get(ctx context.Context, shopID, orderID string) (SavedOrder, error)

	// Volume totals the orders of every shop paid at or after start and before
	// end. It lists distributors by ID and leaves out those with no
	// order. Both times are cut to the microsecond first, and each has to be in a
	// year from 1 to 9999 in UTC.
	Volume(ctx context.Context, start, end time.Time) ([]DistributorVolume, error)
}
