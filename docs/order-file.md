# The order file

`mlmforge orders load` reads this file and saves the orders in it. This guide is for the person who writes the script that makes the file from a shop's data.

**Load no real orders until MLM-1380 is settled.** No command can correct or remove one saved order yet. The command does not stop you.

## Three things to get right

A mistake in any of these is saved with no error.

- **Always spell a shop the same way, capitals included.** `web` and `Web` are two shops. If the name changes, an order sent again is saved again and counts twice.
- **Put the distributor in `distributor_id`, not the buyer.** The order counts toward this person's volume. When a customer bought the order, the customer goes in `customer_id`.
- **Put the time the payment succeeded in `paid_at`, not the time the order shipped.** It decides which period the order counts in.

## The format

The file is UTF-8 text in the JSON Lines format. Each line holds one order. This order is wrapped to fit. In the file it is one line.

```json
{"shop_id":"web","order_id":"1001",
 "distributor_id":"7b0c1c52-6a0e-4c0f-9a53-0f6f5c1f2a11","customer_id":null,
 "market_id":"US","order_type":"store","currency":"USD","total":71.42,
 "paid_at":"2026-12-01T14:03:00-07:00",
 "items":[{"product_id":"P1","quantity":3,"unit_price":20.00,"unit_cv":10.10}]}
```

| Key | Value |
|---|---|
| `shop_id` | The system that sold the order, such as a web shop. A company with one shop sends one fixed name |
| `order_id` | The ID the shop gave the order. Two shops can use the same one |
| `distributor_id` | UUID of the distributor whose volume the order counts in |
| `customer_id` | UUID of the customer who bought the order. It is `null` when the distributor bought it |
| `market_id` | The market the order was sold in |
| `order_type` | `signup`, `store` or `autoship` |
| `currency` | ISO 4217 code, such as `USD`. It applies to the total and to every item |
| `total` | What was charged. It can differ from the sum of the items, because of shipping, tax or a discount |
| `paid_at` | RFC 3339 time with `Z` or an offset |
| `items` | List with at least one item |
| `product_id` | The product |
| `quantity` | Whole number of units, with no decimal point |
| `unit_price` | Price of one unit |
| `unit_cv` | Commissionable volume of one unit |

- Every key is required. Only `customer_id` can be `null`.
- A key that is not in the table is refused. So is a key in other capitals and a key that appears twice.
- An amount is a bare number, such as `71.42`. Text such as `"71.42"` is refused. An amount has at most 10 decimal places, is not negative and is below 10^15.
- A text value has at most 200 bytes and does not start or end with a space.
- `paid_at` can't be more than 5 minutes ahead of the clock of the computer that loads the file.
- A line has at most 1,048,576 bytes.
- Blank lines are skipped. They still count in line numbers.
- Nothing checks that a distributor, customer, market or product exists.

## Loading a file

Start with a dry run. It makes the checks and saves nothing.

```bash
mlmforge orders load --file orders.jsonl --dry-run
```

```bash
mlmforge orders load --file orders.jsonl
```

The database URL comes from `--db-url` or from `DATABASE_URL`.

Give the command a regular file, not a pipe. If you stop a load that reads a pipe, it can end with exit 0 before the whole file was read.

```
line 14 refused: order "1001" from shop "web": distributor_id "x" is not a UUID
line 90 refused: order "1077" from shop "web": already saved with other content in: item 2 unit_price, total

orders read: 120
saved: 110
already saved: 8
refused: 2
paid from 2026-12-01T00:14:09Z to 2026-12-27T22:51:40Z
shop "web": 98 orders
shop "Web": 20 orders, none saved before this load
Error: 2 of 120 orders refused
```

Check four things.

- Compare `orders read` with the number of orders your script wrote. A file that was cut off at the end of a line has no other sign.
- Look for a shop that you expected to have saved orders and that is marked as having none. Its name may be spelled another way.
- Compare the two payment times with the period you meant to load. They are in UTC.
- Read each refused order. The first 100 are listed.

A dry run does not compare two orders in the same file with each other. It also can't find a refusal that only the database makes.

## After a refusal

The other orders of the file are saved. Correct the refused orders in the script, make the file again and load all of it. An order that is already saved with the same content is counted as already saved. Nothing is counted twice.

An order that is "already saved with other content" can't be corrected by loading it. The saved order stays as it was. MLM-1380 covers corrections.

## When a load stops early

A load stops at the first database failure, at Ctrl-C and when the file can't be read. It prints the counts so far. Load the same file again. A second Ctrl-C ends the command at once, without the counts.

`result unknown: 1` means that the database failed during a save. That order may or may not be saved. Loading the file again settles it.

The command exits 0 when it read the whole file and refused no order. It exits 1 when it refused an order, stopped early or could not start. A second Ctrl-C or a closed output pipe can end it by a signal instead.
