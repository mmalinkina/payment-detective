package main

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

const schema = `
CREATE SEQUENCE IF NOT EXISTS demo_order_ids AS INTEGER START WITH 844;
CREATE TABLE IF NOT EXISTS orders (
 id INTEGER PRIMARY KEY,
 payment_id TEXT NOT NULL UNIQUE,
 event_id TEXT NOT NULL UNIQUE,
 amount_minor BIGINT NOT NULL CHECK (amount_minor > 0),
 currency TEXT NOT NULL,
 paid BOOLEAN NOT NULL DEFAULT FALSE
);
ALTER TABLE orders ADD COLUMN IF NOT EXISTS refunded BOOLEAN NOT NULL DEFAULT FALSE
 CHECK (NOT refunded OR NOT paid);
CREATE TABLE IF NOT EXISTS inbox (
 event_id TEXT PRIMARY KEY,
 order_id INTEGER NOT NULL UNIQUE REFERENCES orders(id)
);
CREATE TABLE IF NOT EXISTS attempts (
 id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 order_id INTEGER NOT NULL REFERENCES orders(id),
 status TEXT NOT NULL,
 result TEXT NOT NULL
);
CREATE SEQUENCE IF NOT EXISTS comparison_ids;
CREATE TABLE IF NOT EXISTS comparison_payments (
 run_id BIGINT NOT NULL,
 protected BOOLEAN NOT NULL,
 delivery SMALLINT NOT NULL CHECK (delivery IN (1, 2)),
 PRIMARY KEY (run_id, protected, delivery)
);
CREATE UNIQUE INDEX IF NOT EXISTS comparison_payments_deduplicated
 ON comparison_payments (run_id) WHERE protected;
INSERT INTO orders (id, payment_id, event_id, amount_minor, currency)
VALUES (842, 'pay_842', 'evt_842_confirmed', 2000, 'EUR'),
       (843, 'pay_843', 'evt_843_confirmed', 4550, 'EUR')
ON CONFLICT (id) DO NOTHING;
`

var errInvalidEvent = errors.New("event does not match the order")

type notification struct {
	Type        string `json:"type,omitempty"`
	EventID     string `json:"event_id"`
	PaymentID   string `json:"payment_id"`
	OrderID     int    `json:"order_id"`
	AmountMinor int64  `json:"amount_minor"`
	Currency    string `json:"currency"`
}

type order struct {
	notification
	Paid     bool
	Refunded bool
	Applied  int
}

type deliveryAttempt struct {
	Status string
	Result string
}

type store struct{ db *sql.DB }

func openStore(config *pgx.ConnConfig) (*store, error) {
	db := stdlib.OpenDB(*config)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if _, err := db.ExecContext(ctx, schema); err != nil {
		db.Close()
		return nil, err
	}
	return &store{db}, nil
}

func (s *store) newDemoOrder(ctx context.Context) (int, error) {
	var id int
	err := s.db.QueryRowContext(ctx, `
  WITH next_order AS (SELECT nextval('demo_order_ids') AS id)
  INSERT INTO orders (id, payment_id, event_id, amount_minor, currency)
  SELECT id, 'pay_' || id, 'evt_' || id || '_confirmed', 2000, 'EUR'
  FROM next_order
  RETURNING id`).Scan(&id)
	return id, err
}

func (s *store) getOrder(ctx context.Context, id int) (order, error) {
	var o order
	err := s.db.QueryRowContext(ctx, `
  SELECT id, payment_id, event_id, amount_minor, currency, paid, refunded,
    (SELECT COUNT(*) FROM inbox WHERE order_id = orders.id)
  FROM orders WHERE id = $1`, id).
		Scan(&o.OrderID, &o.PaymentID, &o.EventID, &o.AmountMinor, &o.Currency, &o.Paid, &o.Refunded, &o.Applied)
	return o, err
}

func (s *store) apply(ctx context.Context, event notification) (bool, error) {
	return s.applyPayment(ctx, event, nil)
}

func (s *store) applyPayment(ctx context.Context, event notification, beforeCommit func()) (bool, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	result, err := tx.ExecContext(ctx, `
  INSERT INTO inbox (event_id, order_id)
  SELECT event_id, id FROM orders
  WHERE id = $1 AND payment_id = $2 AND event_id = $3 AND amount_minor = $4 AND currency = $5
  ON CONFLICT(event_id) DO NOTHING`,
		event.OrderID, event.PaymentID, event.EventID, event.AmountMinor, event.Currency)
	if err != nil {
		return false, err
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if inserted == 0 {
		var duplicate bool
		err := tx.QueryRowContext(ctx, `
   SELECT EXISTS (SELECT 1 FROM orders JOIN inbox ON inbox.order_id = orders.id
   WHERE orders.id = $1 AND payment_id = $2 AND inbox.event_id = $3
   AND amount_minor = $4 AND currency = $5)`,
			event.OrderID, event.PaymentID, event.EventID, event.AmountMinor, event.Currency).Scan(&duplicate)
		if err != nil {
			return false, err
		}
		if !duplicate {
			return false, errInvalidEvent
		}
		return false, tx.Commit()
	}
	if _, err := tx.ExecContext(ctx, "UPDATE orders SET paid = TRUE WHERE id = $1 AND NOT refunded", event.OrderID); err != nil {
		return false, err
	}
	if beforeCommit != nil {
		beforeCommit()
	}
	return true, tx.Commit()
}

func (s *store) applyRefund(ctx context.Context, event notification) error {
	if event.EventID != refundEventID(event.OrderID) {
		return errInvalidEvent
	}
	result, err := s.db.ExecContext(ctx, `
		UPDATE orders SET paid = FALSE, refunded = TRUE
		WHERE id = $1 AND payment_id = $2 AND amount_minor = $3 AND currency = $4`,
		event.OrderID, event.PaymentID, event.AmountMinor, event.Currency)
	if err != nil {
		return err
	}
	matched, err := result.RowsAffected()
	if err == nil && matched == 0 {
		return errInvalidEvent
	}
	return err
}

func (s *store) startAttempt(ctx context.Context, orderID int) (int64, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `
  INSERT INTO attempts (order_id, status, result) VALUES ($1, 'Unknown', 'No response recorded')
  RETURNING id`, orderID).Scan(&id)
	return id, err
}

func (s *store) finishAttempt(ctx context.Context, id int64, attempt deliveryAttempt) error {
	_, err := s.db.ExecContext(ctx,
		"UPDATE attempts SET status = $1, result = $2 WHERE id = $3", attempt.Status, attempt.Result, id)
	return err
}

func (s *store) history(ctx context.Context, id int) ([]deliveryAttempt, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT status, result FROM attempts WHERE order_id = $1 ORDER BY id", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var attempts []deliveryAttempt
	for rows.Next() {
		var attempt deliveryAttempt
		if err := rows.Scan(&attempt.Status, &attempt.Result); err != nil {
			return nil, err
		}
		attempts = append(attempts, attempt)
	}
	return attempts, rows.Err()
}
