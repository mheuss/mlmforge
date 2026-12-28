# Commerce Use-Cases

Use-cases for the Commerce bounded context.

## Table of Contents

- [UC-COM-001: Save a completed order once](#uc-com-001-save-a-completed-order-once)
- [UC-COM-002: Total each distributor's volume between two times](#uc-com-002-total-each-distributors-volume-between-two-times)
- [UC-COM-003: Load orders from a file](#uc-com-003-load-orders-from-a-file)

---

### UC-COM-001: Save a completed order once

**Added:** Unreleased (MLM-1371)
**Files:** `internal/commerce/interfaces.go` (`OrderStore`), `internal/commerce/orders.go`, `internal/commerce/orders_postgres.go`, `internal/commerce/events_json.go`

**Problem:** The system has to keep each paid order. The same order can arrive more than once.

**Solution:** `OrderStore.Save` checks an `OrderCompleted` and stores it with its lines. It stores all of them or none. A second save with the same content changes nothing and sets `AlreadySaved`. A second save with other content returns an `*OrderConflictError` that names the shop, the ID and the fields that differ. Its message names the first 10 fields. `Fields` holds them all. An order that breaks a rule returns an error that wraps an `*OrderRefusedError`. So does one that Postgres refuses for a value or a constraint. Any other error is a failure, such as a lost connection. `Check` answers like `Save` and writes nothing. `HasOrders` says whether a shop has any saved order. `Get` takes the shop and the ID. It reads one order back. When there is none, its error wraps `ErrOrderNotFound`.

**Usage:**
```go
orders := commerce.NewPostgresOrders(pool)
result, err := orders.Save(ctx, order)
var conflict *commerce.OrderConflictError
var broken *commerce.OrderRefusedError
switch {
case errors.As(err, &conflict), errors.As(err, &broken):
	refused = append(refused, err)
case err != nil:
	return err
case result.AlreadySaved:
	repeats++
default:
	saved++
}
```

**Notes:**
- `ShopID` is the system that sold the order, such as a web shop. Every order must name one. The same `OrderID` from two shops is two orders.
- **A shop's name must never change once orders are saved under it. Always spell it the same way. Capitals count.** `web` and `Web` are two shops. If the name changed, a resent order would be saved again and count twice.
- `UserID` is the distributor whose volume the order counts in. On a customer's order, `CustomerID` names the buyer.
- `CompletedAt` is when payment succeeded. It decides which period the order counts in. `Save` can't tell a wrong date from a right one. Nothing can correct a saved order.
- A paid autoship order is an `OrderCompleted` with the type `autoship`. It is not an `AutoshipProcessed`.
- `Save` does not check that the distributor, customer, market or products exist. It does not check that the total matches the lines.
- `Price` and `CVPoints` on a line are for one unit.
- Decoding refuses order JSON with a missing or null total, quantity, price or CV. It also refuses a missing, null or empty shop.
- Decoding refuses a key it doesn't know, on the order and on each line. Otherwise a misspelled `CustomerID` would make a customer's order the distributor's own. The error names the key. A loader for a shop's own file has to pick out the fields it needs before it decodes an order.
- `Save` compares the lines in order. The same lines in another order are other content.
- `OrderStore` can't change or delete a saved order.
- Related: UC-COM-002, UC-COM-003, UC-PLATFORM-003, UC-PLATFORM-004.

---

### UC-COM-002: Total each distributor's volume between two times

**Added:** Unreleased (MLM-1371)
**Files:** `internal/commerce/interfaces.go` (`OrderStore`), `internal/commerce/order_volume.go`

**Problem:** Rank evaluation needs what each distributor sold in a period.

**Solution:** `OrderStore.Volume` totals the orders paid at or after a start time and before an end time. Each distributor's own orders and their customers' orders are separate. Each has a count and a CV total for signup, store and autoship orders. It adds up the orders of every shop.

**Usage:**
```go
volumes, err := orders.Volume(ctx, start, end)
if err != nil {
	return err
}
for _, v := range volumes {
	counted := []commerce.VolumeByType{v.Own}
	if customersCount { // true until a plan setting for it exists
		counted = append(counted, v.Customers)
	}
	personal := decimal.Zero
	for _, c := range counted {
		personal = personal.Add(c.Store.CV.Decimal).Add(c.Autoship.CV.Decimal)
		if signupsCount { // from the plan
			personal = personal.Add(c.Signup.CV.Decimal)
		}
	}
	record(v.UserID, personal, v.Ordered())
}
```

**Notes:**
- A distributor with no orders in the range is not in the list. The caller supplies the full list of distributors.
- A customer's order counts toward the distributor's personal volume by default. The caller adds it.
- The caller reads the plan to decide whether signup orders count.
- A period ends at midnight in the company's own time zone. Take its start and end from `period.Sequence.Bounds`, with the company's zones (UC-PLATFORM-008).
- An order saved after its period was read is not in the earlier total. ADR-031 says why `saved_at` alone can't find every such order.
- `Ordered` looks only at the distributor's own orders. A signup order counts.
- Set both times. Each must fall in a year from 1 to 9999 in UTC. `Volume` refuses Go's largest time as an end.
- `Volume` does not take off refunds.
- Related: UC-COM-001.

---

### UC-COM-003: Load orders from a file

**Added:** Unreleased (MLM-1372)
**Files:** `internal/commerce/order_file.go`, `internal/commerce/order_load.go`, `cmd/mlmforge/orders.go`, `docs/order-file.md`

**Problem:** A company has to get its shops' orders into the system.

**Solution:** `mlmforge orders load` reads a file with one JSON order on each line. `OrderFile.Next` returns each order with its line number, or the reason the line holds none. `OrderLoader.Load` saves each order and goes on after a refused one. It returns the counts, the payment time range and the number of orders from each of the first 20 shops. It also lists up to 20 later shops that had no saved orders. It counts the orders of other shops together. It says when one of those shops had no saved orders. Refused orders are left out of the time range and the shops. Any other failure stops it. It then returns the counts so far. With `DryRun` it checks each order and saves none.

**Usage:**
```go
loader := commerce.OrderLoader{
	Orders:  commerce.NewPostgresOrders(pool),
	Now:     time.Now,
	Refused: func(line int, reason string) { report(line, reason) },
}
load, err := loader.Load(ctx, commerce.NewOrderFile(file))
show(load) // The counts hold even when err is not nil
if err != nil {
	return err
}
```

**Notes:**
- **No real orders may be loaded until MLM-1380 is settled.** No command can correct or remove one saved order.
- Loading a file again is safe. An order that is already saved with the same content is counted and not changed.
- The end of `ctx` stops the load between two orders. It never interrupts a save.
- `Unknown` counts an order whose save failed. It may or may not be saved. Load the file again to find out.
- `ShopOrders.New` is a hint that a shop is spelled another way than before. Another load can save the shop's first order at the same time.
- The reasons use the file's keys, such as `item 2 unit_price`.
- The payment time has to be at most 5 minutes after `Now`. `Save` has no such rule.
- Nothing records who ran a load or from which file. MLM-1381 covers that.
- Related: UC-COM-001.
