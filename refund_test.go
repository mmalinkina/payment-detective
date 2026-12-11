package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRefundTakesPrecedenceOverPaymentConfirmation(t *testing.T) {
	storage, err := openStore(testDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	defer storage.db.Close()
	app := testApp(t, storage)
	ctx := context.Background()

	for _, refundFirst := range []bool{true, false} {
		name := "confirmation first"
		if refundFirst {
			name = "refund first"
		}
		t.Run(name, func(t *testing.T) {
			id, err := storage.newDemoOrder(ctx)
			if err != nil {
				t.Fatal(err)
			}
			initial, err := storage.getOrder(ctx, id)
			if err != nil {
				t.Fatal(err)
			}

			send := func(event map[string]any, want int) {
				t.Helper()
				body, err := json.Marshal(event)
				if err != nil {
					t.Fatal(err)
				}
				response := httptest.NewRecorder()
				app.ServeHTTP(response, httptest.NewRequest(http.MethodPost, webhookPath, bytes.NewReader(body)))
				if response.Code != want {
					t.Fatalf("deliver %v: got HTTP %d, want %d", event["type"], response.Code, want)
				}
			}
			confirmation := map[string]any{
				"event_id": initial.EventID, "payment_id": initial.PaymentID,
				"order_id": id, "amount_minor": initial.AmountMinor, "currency": initial.Currency,
			}
			refund := map[string]any{
				"type": "payment.refunded", "event_id": strings.TrimSuffix(initial.EventID, "_confirmed") + "_refunded",
				"payment_id": initial.PaymentID, "order_id": id,
				"amount_minor": initial.AmountMinor, "currency": initial.Currency,
			}

			if refundFirst {
				send(refund, http.StatusNoContent)
				send(confirmation, http.StatusNoContent)
			} else {
				send(confirmation, http.StatusNoContent)
				send(refund, http.StatusNoContent)
			}
			send(confirmation, http.StatusOK)
			final, err := storage.getOrder(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if !final.Refunded || final.Paid || final.Applied != 1 {
				t.Fatalf("refund must remain final after confirmation: refunded=%t, paid=%t, confirmations=%d", final.Refunded, final.Paid, final.Applied)
			}
		})
	}
}

func TestRefundDemoShowsFinalOrderStatus(t *testing.T) {
	storage, err := openStore(testDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	defer storage.db.Close()
	app := testApp(t, storage)

	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/orders/new", strings.NewReader("scenario=refund-before-confirmation"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	app.ServeHTTP(response, request)
	path := response.Header().Get("Location")
	if response.Code != http.StatusSeeOther || !strings.HasPrefix(path, "/orders/") {
		t.Fatalf("run refund demo: HTTP %d, location %q", response.Code, path)
	}

	page := httptest.NewRecorder()
	app.ServeHTTP(page, httptest.NewRequest(http.MethodGet, path, nil))
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "Order refunded") ||
		!strings.Contains(page.Body.String(), "The payment confirmation was recorded. The order stays refunded.") {
		t.Fatalf("expected a refunded order after late confirmation: HTTP %d", page.Code)
	}
}
