# Payment Detective

A Go and PostgreSQL demo of payment webhook retries. Drop the first payment
message or the store’s reply, then see which attempt recorded the payment.

![Payment Detective shows a lost reply and two delivery attempts with one payment recorded](docs/payment-retry.gif)

## Run it locally

With Go 1.23 or later and PostgreSQL running on port 5432, run these commands
from the repository root. Skip `createdb` if the database already exists.

```sh
createdb -h 127.0.0.1 payment_detective
export PAYMENT_DETECTIVE_DATABASE_URL="postgres://${USER}@127.0.0.1:5432/payment_detective?sslmode=disable"
go run .
```

Open [order 842](http://127.0.0.1:8080/orders/842). Set
`PAYMENT_DETECTIVE_PORT=8081` if port 8080 is busy.

## Try both cases

Choose a case under **What goes missing?** and click **Run recovery demo**.

- **The store’s reply.** The store saves the payment, but its reply never gets back to the sender. The page says **The store saved the payment before the retry**.
- **The payment message.** The first attempt stops before the store processes the message. The page says **The store saved the payment on the retry**.

Open **Delivery history** to see the two attempts. **Notifications applied** should be **1** in either case. To compare, choose the other option under **Next demo** and click **Run another demo**. That opens a new €20 order. The previous order keeps its history.

## Compare two handlers

Open [Compare handlers](http://127.0.0.1:8080/compare), send a test payment
and drop the reply, then retry. Both handlers start with one record. After
the retry, the unprotected handler has two records and the protected one
still has one. The comparison uses separate PostgreSQL test records and
simulates the lost reply.

## Crash before and after commit

Open [Crash experiment](http://127.0.0.1:8080/crash) and choose **Run both
crash cases**. The app creates two test orders and runs a separate payment
worker for each. One worker exits before PostgreSQL commits its transaction;
the other exits right after commit. A fresh worker retries each payment.
The page shows the records that survived the exit and what each retry did.

## Why the retry is safe

Every payment message has an event ID. In [the store code](store.go), PostgreSQL saves that ID and marks the order paid in one transaction. If the message arrives again, the store finds the event ID and confirms receipt. The order stays paid, and the count stays at one. The database keeps the event ID across app restarts.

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
`Idempotency-Key`. It expects exactly one record before and after the retry.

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

## Run the tests

Use a separate PostgreSQL database for tests. Create it once.

```sh
createdb -h 127.0.0.1 payment_detective_test
export PAYMENT_DETECTIVE_TEST_DATABASE_URL="postgres://${USER}@127.0.0.1:5432/payment_detective_test?sslmode=disable"
go test -race -v ./...
```

The database tests use temporary schemas and skip when
`PAYMENT_DETECTIVE_TEST_DATABASE_URL` is unset.
