package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"html/template"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

func TestLostResponseAndRestart(t *testing.T) {
	config := testDatabase(t)
	storage, err := openStore(config)
	if err != nil {
		t.Fatal(err)
	}

	app := testApp(t, storage)
	initial := httptest.NewRecorder()
	app.ServeHTTP(initial, httptest.NewRequest(http.MethodGet, "/orders/842", nil))
	if !strings.Contains(initial.Body.String(), "Run recovery demo") {
		t.Fatal("fresh order should offer the lost reply simulation")
	}
	if status := deliver(app, true); status != http.StatusSeeOther {
		t.Fatalf("send with lost response: %d", status)
	}
	if err := storage.db.Close(); err != nil {
		t.Fatal(err)
	}
	storage, err = openStore(config)
	if err != nil {
		t.Fatal(err)
	}
	defer storage.db.Close()
	app = testApp(t, storage)

	summary := httptest.NewRecorder()
	app.ServeHTTP(summary, httptest.NewRequest(http.MethodGet, "/orders/842", nil))
	for _, want := range []string{"No response received", "Saved the payment", "No reply confirming receipt", "Retry delivery", "20.00 EUR"} {
		if !strings.Contains(summary.Body.String(), want) {
			t.Errorf("summary missing %q", want)
		}
	}
	if status := deliver(app, false); status != http.StatusSeeOther {
		t.Fatalf("resend after restart: %d", status)
	}
	complete := httptest.NewRecorder()
	app.ServeHTTP(complete, httptest.NewRequest(http.MethodGet, "/orders/842", nil))
	if !strings.Contains(complete.Body.String(), "Received the store’s reply") ||
		strings.Contains(complete.Body.String(), "Retry delivery") {
		t.Fatal("completed order should show the acknowledgement and remove the retry action")
	}
	if !strings.Contains(complete.Body.String(), "Run another demo") {
		t.Fatal("completed order should let the user start a new demo")
	}
	created := httptest.NewRecorder()
	app.ServeHTTP(created, httptest.NewRequest(http.MethodPost, "/orders/new", nil))
	location := created.Header().Get("Location")
	if created.Code != http.StatusSeeOther || location != "/orders/844" {
		t.Fatalf("new demo: status %d, location %q", created.Code, location)
	}
	fresh := httptest.NewRecorder()
	app.ServeHTTP(fresh, httptest.NewRequest(http.MethodGet, location, nil))
	if !strings.Contains(fresh.Body.String(), "Run recovery demo") {
		t.Fatal("the new order should be ready to run the simulation")
	}
	ctx := context.Background()
	o, err := storage.getOrder(ctx, 842)
	if err != nil {
		t.Fatal(err)
	}
	if !o.Paid || o.Applied != 1 {
		t.Fatalf("wrong order state: %+v", o)
	}
	history, err := storage.history(ctx, 842)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 2 || history[0].Status != "Unknown" || history[1].Status != "HTTP 200" {
		t.Fatalf("wrong delivery history: %+v", history)
	}
	other, err := storage.getOrder(ctx, 843)
	if err != nil || other.Paid || other.Applied != 0 {
		t.Fatalf("other order affected: %+v, %v", other, err)
	}
}

func TestAutomaticRecovery(t *testing.T) {
	storage, err := openStore(testDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	defer storage.db.Close()

	app := testApp(t, storage)
	request := httptest.NewRequest(http.MethodPost, "/orders/842/deliver", strings.NewReader("scenario=drop-response"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	app.ServeHTTP(response, request)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("recovery demo: %d", response.Code)
	}

	ctx := context.Background()
	history, err := storage.history(ctx, 842)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 2 || history[0].Status != "Unknown" || history[1].Status != "HTTP 200" {
		t.Fatalf("expected a lost reply followed by automatic recovery, got %+v", history)
	}
	o, err := storage.getOrder(ctx, 842)
	if err != nil || !o.Paid || o.Applied != 1 {
		t.Fatalf("payment must be applied once: %+v, %v", o, err)
	}

	request = httptest.NewRequest(http.MethodPost, "/orders/new", strings.NewReader("scenario=drop-message"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response = httptest.NewRecorder()
	app.ServeHTTP(response, request)
	if response.Code != http.StatusSeeOther || response.Header().Get("Location") != "/orders/844" {
		t.Fatalf("new recovery demo: %d, %s", response.Code, response.Header().Get("Location"))
	}
	for _, result := range []struct {
		path    string
		heading string
	}{
		{"/orders/842", "The store saved the payment before the retry"},
		{"/orders/844", "The store saved the payment on the retry"},
	} {
		page := httptest.NewRecorder()
		app.ServeHTTP(page, httptest.NewRequest(http.MethodGet, result.path, nil))
		for _, want := range []string{"<h2>" + result.heading + "</h2>", `<label for="scenario">Next demo</label>`} {
			if !strings.Contains(page.Body.String(), want) {
				t.Errorf("%s is missing %q", result.path, want)
			}
		}
	}

	history, err = storage.history(ctx, 844)
	if err != nil || len(history) != 2 || history[0].Status != "Unknown" || history[1].Status != "HTTP 204" {
		t.Fatalf("new order should apply the payment on retry: %+v, %v", history, err)
	}
}

func TestLostMessageNeverApplied(t *testing.T) {
	storage, err := openStore(testDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	defer storage.db.Close()

	app := testApp(t, storage)
	request := httptest.NewRequest(http.MethodPost, "/orders/842/deliver", strings.NewReader("fault=drop-message"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	app.ServeHTTP(response, request)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("send with lost message: %d", response.Code)
	}
	ctx := context.Background()
	o, err := storage.getOrder(ctx, 842)
	if err != nil || o.Paid || o.Applied != 0 {
		t.Fatalf("lost message must not have applied the payment: %+v, %v", o, err)
	}
	if status := deliver(app, false); status != http.StatusSeeOther {
		t.Fatalf("retry: %d", status)
	}
	o, err = storage.getOrder(ctx, 842)
	if err != nil || !o.Paid || o.Applied != 1 {
		t.Fatalf("retry must apply the payment once: %+v, %v", o, err)
	}
}

func TestConcurrentDelivery(t *testing.T) {
	storage, err := openStore(testDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	defer storage.db.Close()
	ctx := context.Background()
	o, err := storage.getOrder(ctx, 842)
	if err != nil {
		t.Fatal(err)
	}

	start := make(chan struct{})
	outcomes := make(chan bool, 8)
	var workers sync.WaitGroup
	for i := 0; i < cap(outcomes); i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			applied, err := storage.apply(ctx, o.notification)
			if err != nil {
				t.Error(err)
			}
			outcomes <- applied
		}()
	}
	close(start)
	workers.Wait()
	close(outcomes)
	applied := 0
	for outcome := range outcomes {
		if outcome {
			applied++
		}
	}
	if applied != 1 {
		t.Fatalf("applied %d times, want 1", applied)
	}

	app := testApp(t, storage)
	mismatched := strings.NewReader(`{"event_id":"evt_842_confirmed","payment_id":"pay_842","order_id":842,"amount_minor":9000,"currency":"EUR"}`)
	response := httptest.NewRecorder()
	app.ServeHTTP(response, httptest.NewRequest(http.MethodPost, webhookPath, mismatched))
	if response.Code != http.StatusUnprocessableEntity {
		t.Fatalf("mismatched amount: %d", response.Code)
	}
}

func testDatabase(t *testing.T) *pgx.ConnConfig {
	t.Helper()
	dsn := os.Getenv("PAYMENT_DETECTIVE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set PAYMENT_DETECTIVE_TEST_DATABASE_URL to run PostgreSQL integration tests")
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid PAYMENT_DETECTIVE_TEST_DATABASE_URL")
	}
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("payment_test_%x", suffix)
	schema := pgx.Identifier{name}.Sanitize()
	admin := stdlib.OpenDB(*config)
	t.Cleanup(func() { admin.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := admin.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	config.RuntimeParams["search_path"] = name
	return config
}

func deliver(app http.Handler, fault bool) int {
	body := ""
	if fault {
		body = "fault=drop-response"
	}
	request := httptest.NewRequest(http.MethodPost, "/orders/842/deliver", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response := httptest.NewRecorder()
	app.ServeHTTP(response, request)
	return response.Code
}

func testApp(t *testing.T, storage *store) http.Handler {
	t.Helper()
	var app http.Handler
	client := &http.Client{Transport: localTransport(func(request *http.Request) (response *http.Response, err error) {
		defer func() {
			if fault := recover(); fault != nil {
				if fault != http.ErrAbortHandler {
					panic(fault)
				}
				err = http.ErrAbortHandler
			}
		}()
		recorder := httptest.NewRecorder()
		app.ServeHTTP(recorder, request)
		return recorder.Result(), nil
	})}
	page, err := template.ParseFiles("index.html")
	if err != nil {
		t.Fatal(err)
	}
	app = newApp(client, "http://localhost", page, storage)
	return app
}

type localTransport func(*http.Request) (*http.Response, error)

func (transport localTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	defer request.Body.Close()
	return transport(request)
}

func TestDemoReportsAppliedCount(t *testing.T) {
	storage, err := openStore(testDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	defer storage.db.Close()

	app := testApp(t, storage)
	assertCount := func(want string) {
		t.Helper()
		response := httptest.NewRecorder()
		app.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/orders/842/applied-count", nil))
		if response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != want {
			t.Fatalf("count: got status %d and %q, want HTTP 200 and %q", response.Code, response.Body.String(), want)
		}
	}
	assertCount("0")
	if status := deliver(app, true); status != http.StatusSeeOther {
		t.Fatalf("deliver payment: %d", status)
	}
	assertCount("1")
}
