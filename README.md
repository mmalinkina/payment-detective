# Payment Detective

A Go and PostgreSQL demo of payment webhook retries. See when a retry
creates a duplicate, what survives a worker crash, and how the store handles
a payment confirmation that arrives after a refund.

![Payment Detective shows duplicate protection, recovery before and after commit, and an order that stays refunded after a late payment confirmation](docs/payment-retry.gif)

- **Compare handlers** sends the same event twice. Without duplicate protection
  the store records two payments. With protection it records one.
- **Crash experiment** shows what PostgreSQL keeps when a worker exits before
  or after `COMMIT`.
- **Refund before confirmation** delivers the refund first. The store records
  the late confirmation and the order stays **Refunded**.

## Run it locally

With Go 1.23 or later and PostgreSQL running on port 5432, run these commands
from the repository root. Skip `createdb` if the database already exists.

```sh
createdb -h 127.0.0.1 payment_detective
export PAYMENT_DETECTIVE_DATABASE_URL="postgres://${USER}@127.0.0.1:5432/payment_detective?sslmode=disable"
go run .
```

The demo uses port 8080 by default. If that port is busy, start the app with
`PAYMENT_DETECTIVE_PORT=8081 go run .` and use port 8081 in the links below.

## Compare two handlers

1. Open [Compare handlers](http://127.0.0.1:8080/compare).
2. Click **Send payment and drop the reply**. Both handlers record the payment
   once. The demo simulates the lost reply.
3. Click **Retry the same payment**. The unprotected handler now has **2 records**.
   The protected handler recognizes the event ID and still has **1 record**.

## Crash before and after commit

Open [Crash experiment](http://127.0.0.1:8080/crash) and click **Run both crash
cases**. The app creates two test orders and runs a separate payment worker for
each. Each worker exits at the selected point. A fresh worker then retries the
same payment.

| When the worker exits | Records after exit | What the retry does | Records after retry |
| --- | ---: | --- | ---: |
| Before `COMMIT` | 0 | Records the payment | 1 |
| After `COMMIT` | 1 | Finds the saved payment | 1 |

## Try a lost payment message or reply

Open [order 842](http://127.0.0.1:8080/orders/842). Select **Lose the store’s
reply** or **Lose the payment message** under **Delivery scenario**, then click
**Run recovery demo**. If the order has already been used, select the scenario
under **Next demo** and click **Run another demo** to use a fresh order.

- If the reply is lost, the store already has the payment when the retry arrives.
- If the payment message is lost, the retry is the first delivery the store sees.

Open **Delivery history** to see both attempts. **Notifications applied** is **1**
in either case.

## Deliver a refund before confirmation

Select **Refund arrives before confirmation** on a fresh order and click
**Run recovery demo**. If you have already run another scenario, select it
under **Next demo** and click **Run another demo** instead.

The store applies the full refund first and records the payment confirmation
when it arrives. The order stays **Refunded**.

The confirmation updates only orders that have not been refunded. The
database also prevents an order from being both paid and refunded. The
integration test checks both delivery orders and a duplicate confirmation.

## Why the retry is safe

Every payment message has an event ID. In [the store code](store.go), PostgreSQL saves that ID and marks the order paid in one transaction if it has not been refunded. If the same message arrives again, the store confirms receipt using the saved event ID. The confirmation count stays at one. The database keeps the event ID across app restarts.

The demo uses sample orders and binds to your computer. The sender and store run in the same Go app and talk to each other over HTTP. The automatic retry runs once during the demo request.

### Try a restart between attempts

1. With the app running, choose an unused order. The example uses order 842. This request runs the first attempt and drops the store’s reply before the sender can record it.

   ```sh
   curl -fsS -o /dev/null --data 'fault=drop-response' \
     http://127.0.0.1:8080/orders/842/deliver
   ```

2. Stop and restart the app using the same database. Open that order in your browser.
3. Click **Retry delivery**. Under **Delivery history**, confirm that **Notifications applied** is **1**.

## Check retries from the command line

`payment-check` drops the first POST response and retries with the same
`Idempotency-Key`. It expects a record count of **0 before delivery**, **1 after the first request**, and **1 after the retry**.

Try it against the running demo before delivering a payment for order 842:

```sh
go run ./cmd/payment-check \
  -post http://127.0.0.1:8080/webhooks/payment \
  -count http://127.0.0.1:8080/orders/842/applied-count \
  -key evt_842_confirmed <<'JSON'
{"event_id":"evt_842_confirmed","payment_id":"pay_842","order_id":842,"amount_minor":2000,"currency":"EUR"}
JSON
```

For a second run, create an unpaid demo order:

```sh
curl -fsS -D - -o /dev/null -X POST http://127.0.0.1:8080/orders/new
```

Use the order ID from the `Location` header in place of every `842` in the
command above.

For your own service, use fresh test data and two HTTP URLs on a loopback IP
(`127.0.0.1` or `[::1]`):

- `-post` must apply the operation before returning a successful response.
- `-count` must return a JSON integer for the operation under test. The expected
  counts are 0 before the first POST, 1 after it, and 1 after the retry.

If the checker reports a nonzero count before delivery, start with a fresh
order and a new key. A failure before retry means it could not confirm the
first write. A count of two after retry means the operation was applied twice.

## Run the tests

Use a separate PostgreSQL database for tests. Create it once.

```sh
createdb -h 127.0.0.1 payment_detective_test
export PAYMENT_DETECTIVE_TEST_DATABASE_URL="postgres://${USER}@127.0.0.1:5432/payment_detective_test?sslmode=disable"
go test -race -v ./...
```

The database tests use temporary schemas and skip when
`PAYMENT_DETECTIVE_TEST_DATABASE_URL` is unset.
