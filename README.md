# Payment Detective

A customer pays €20, but the store still shows the order as unpaid. The payment provider sends the store a message about the payment. What should the provider do if the store never replies?

This Go and PostgreSQL demo lets you try two ways that can happen. The sender retries the same message once, and the page shows when the store actually saved the payment.

## Run it locally

The demo runs on your computer. The GitHub page contains the source code and this guide. Start the server before opening the order in your browser.

You need Go 1.23 or later and PostgreSQL. If you use Postgres.app, open it and start the PostgreSQL server. Then open a terminal in the `payment-detective` folder.

1. **Create an empty database.** Run this once. If `payment_detective` already exists, skip this step.

   ```sh
   createdb -h 127.0.0.1 payment_detective
   ```

2. **Tell the app how to connect to PostgreSQL.** Run this in the terminal you will use to start the app. The example uses your Mac username as the PostgreSQL username and assumes PostgreSQL is listening on port `5432`. Adjust the URL if your local setup differs.

   ```sh
   export PAYMENT_DETECTIVE_DATABASE_URL="postgres://${USER}@127.0.0.1:5432/payment_detective?sslmode=disable"
   ```

3. **Start Payment Detective.** The app creates its tables and two sample orders on the first run.

   ```sh
   go run .
   ```

4. **Open the demo.** Keep the terminal running and paste `http://127.0.0.1:8080/orders/842` into your browser’s address bar. The address `127.0.0.1` points to your own computer, so the page is available only while the app is running there.

If the page does not load, check the terminal for a startup error. Press **Ctrl+C** to stop the app. If port `8080` is in use, run `PAYMENT_DETECTIVE_PORT=8081 go run .` and open the same path on port `8081`.

## Try both cases

Choose a case under **What goes missing?** and click **Run recovery demo**.

- **The store’s reply.** The store saves the payment, but its reply never gets back to the sender. The page says **The store saved the payment before the retry**.
- **The payment message.** The first attempt stops before the store processes the message. The page says **The store saved the payment on the retry**.

Open **Delivery history** to see the two attempts. **Notifications applied** should be **1** in either case. To compare, choose the other option under **Next demo** and click **Run another demo**. That opens a new €20 order. The previous order keeps its history.

## Why the retry is safe

Every payment message has an event ID. The store records that ID and marks the order paid in one PostgreSQL transaction. If the same event arrives again, the store can acknowledge it without applying the payment a second time. It can do that even after a restart because the event ID is still in the database.

This is a local demo with fake orders. The sender and store run in the same Go app and talk to each other over HTTP. The automatic retry runs once during the demo request. If you want to restart between attempts, post `fault=drop-response` or `fault=drop-message` to `/orders/842/deliver` on a fresh order, then restart and click **Retry delivery**.

## Run the tests

```sh
createdb -h 127.0.0.1 payment_detective_test
export PAYMENT_DETECTIVE_TEST_DATABASE_URL="postgres://${USER}@127.0.0.1:5432/payment_detective_test?sslmode=disable"
go test -race -v ./...
```

The tests cover both failures, a restart between attempts, simultaneous retries, and rejection of an event with the wrong amount. They use temporary PostgreSQL schemas and skip when the test database URL is unset.
