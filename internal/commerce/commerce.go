// Package commerce saves completed orders and totals their volume. It saves the
// refunds and chargebacks of those orders. It also holds the types for the product
// catalog, autoship and order domain events.
// Multi-currency is handled through regional product catalogs
// with pre-assigned CV values — no cross-currency conversion at runtime.
package commerce
