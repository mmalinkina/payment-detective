# Payment Detective

A customer pays €20, but the store still shows the order as unpaid. The payment provider sends the store a message about the payment. What should the provider do if the store never replies?

This Go and PostgreSQL demo lets you try two ways that can happen. The sender retries the same message once, and the page shows when the store actually saved the payment.

## Run it locally

You need Go 1.23 or later, a running PostgreSQL server, and a PostgreSQL role that can create a database. On macOS, you can start the server from Postgres.app.

If you do not have a local copy, clone the repository and open its directory.

```sh
git clone https://github.com/mmalinkina/payment-detective.git
cd payment-detective
```

Run the following commands from the project directory.

1. **Create an empty database.** Run this once. If `payment_detective` already exists, skip this step.

   ```sh
   createdb -h 127.0.0.1 payment_detective
   ```

2. **Tell the app how to connect to PostgreSQL.** Run this in the terminal you will use to start the app. The example uses your Mac username as the PostgreSQL username and assumes PostgreSQL is listening on port `5432`. Change the username or port if your setup differs. The example uses an unencrypted connection to a local server.

   ```sh
   export PAYMENT_DETECTIVE_DATABASE_URL="postgres://${USER}@127.0.0.1:5432/payment_detective?sslmode=disable"
   ```

3. **Start Payment Detective.** The app creates its tables and sample orders on the first run. When it starts, the terminal prints `Payment Detective: http://127.0.0.1:8080`.

   ```sh
   go run .
   ```

4. **Open the demo.** Keep the terminal running and paste `http://127.0.0.1:8080/orders/842` into your browser’s address bar. The address `127.0.0.1` points to your own computer, so the page is available only while the app is running there.

If the page does not load, check the terminal for a startup error. Press **Ctrl+C** to stop the app. If port `8080` is in use, run `PAYMENT_DETECTIVE_PORT=8081 go run .` and open `http://127.0.0.1:8081/orders/842`.

## Try both cases

Choose a case under **What goes missing?** and click **Run recovery demo**.

- **The store’s reply.** The store saves the payment, but its reply never gets back to the sender. The page says **The store saved the payment before the retry**.
- **The payment message.** The first attempt stops before the store processes the message. The page says **The store saved the payment on the retry**.

Open **Delivery history** to see the two attempts. **Notifications applied** should be **1** in either case. To compare, choose the other option under **Next demo** and click **Run another demo**. That opens a new €20 order. The previous order keeps its history.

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

## Run the tests

Use a separate PostgreSQL database for tests. Create it once.

```sh
createdb -h 127.0.0.1 payment_detective_test
export PAYMENT_DETECTIVE_TEST_DATABASE_URL="postgres://${USER}@127.0.0.1:5432/payment_detective_test?sslmode=disable"
go test -race -v ./...
```

The tests cover both failures, a restart between attempts, simultaneous retries, and rejection of an event with the wrong amount. Each test uses a temporary PostgreSQL schema. The tests skip if you leave `PAYMENT_DETECTIVE_TEST_DATABASE_URL` unset.

## Check retries from the command line

`payment-check` sends a JSON POST to a local test service. It lets the first request finish, drops the response to the test client, then repeats the same request with the same `Idempotency-Key`. It checks that the operation created exactly one record and exits with a nonzero status if the check fails.

Try it against the running demo before delivering a payment for order 842:

```sh
go run ./cmd/payment-check \
  -post http://127.0.0.1:8080/webhooks/payment \
  -count http://127.0.0.1:8080/orders/842/applied-count \
  -key evt_842_confirmed <<'JSON'
{"event_id":"evt_842_confirmed","payment_id":"pay_842","order_id":842,"amount_minor":2000,"currency":"EUR"}
JSON
```

If order 842 is already paid, click **Run another demo** to create a fresh order. Replace all instances of 842 with the new order ID, including those in the event and payment IDs.

For your own service, point `-post` at a test endpoint that applies the operation synchronously. Point `-count` at a read-only test endpoint that returns a JSON integer counting records **for that operation**. Use fresh test data for each run. The checker expects counts of 0 before delivery, 1 before retry, and 1 after retry. Both URLs must use HTTP on a loopback IP such as `127.0.0.1` or `[::1]`. The checker simulates the retry itself, so this scenario verifies the receiver's handling of the duplicate.
