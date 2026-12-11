package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

const webhookPath = "/webhooks/payment"
const (
	faultHeader  = "X-Demo-Delivery-Fault"
	dropMessage  = "drop-message"
	dropResponse = "drop-response"
)

type paymentDemo struct {
	page       *template.Template
	client     *http.Client
	webhookURL string
	store      *store
}

func newApp(client *http.Client, baseURL string, page *template.Template, store *store) http.Handler {
	demo := &paymentDemo{page, client, baseURL + webhookPath, store}
	routes := http.NewServeMux()
	routes.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/orders/842", http.StatusSeeOther)
	})
	routes.HandleFunc("GET /compare", demo.showComparison)
	routes.HandleFunc("POST /compare", demo.startComparison)
	routes.HandleFunc("GET /compare/{id}", demo.showComparison)
	routes.HandleFunc("POST /compare/{id}/retry", demo.retryComparison)
	routes.HandleFunc("GET /crash", demo.showCrashExperiment)
	routes.HandleFunc("POST /crash", demo.runCrashExperiment)
	routes.HandleFunc("GET /orders/{id}", demo.show)
	routes.HandleFunc("GET /orders/{id}/applied-count", demo.appliedCount)
	routes.HandleFunc("POST /orders/new", demo.newOrder)
	routes.HandleFunc("POST /orders/{id}/deliver", demo.deliver)
	routes.HandleFunc("POST "+webhookPath, demo.receive)
	return routes
}

func (d *paymentDemo) loadOrder(w http.ResponseWriter, r *http.Request) (order, bool) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil {
		http.NotFound(w, r)
		return order{}, false
	}
	o, err := d.store.getOrder(r.Context(), id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		http.NotFound(w, r)
	case err != nil:
		serverError(w, err)
	}
	return o, err == nil
}

func (d *paymentDemo) appliedCount(w http.ResponseWriter, r *http.Request) {
	o, ok := d.loadOrder(w, r)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintln(w, o.Applied)
}

func (d *paymentDemo) show(w http.ResponseWriter, r *http.Request) {
	o, ok := d.loadOrder(w, r)
	if !ok {
		return
	}
	attempts, err := d.store.history(r.Context(), o.OrderID)
	if err != nil {
		serverError(w, err)
		return
	}

	var acknowledgement string
	var missingReply bool
	for _, attempt := range attempts {
		switch attempt.Status {
		case "Unknown":
			missingReply = true
		case "HTTP 200", "HTTP 204":
			acknowledgement = attempt.Status
		}
		if acknowledgement != "" {
			break
		}
	}
	view := struct {
		order
		Amount          string
		Attempts        []deliveryAttempt
		Acknowledged    bool
		PaidBeforeRetry bool
		PaidOnRetry     bool
	}{
		order:           o,
		Amount:          fmt.Sprintf("%d.%02d %s", o.AmountMinor/100, o.AmountMinor%100, o.Currency),
		Attempts:        attempts,
		Acknowledged:    acknowledgement != "",
		PaidBeforeRetry: missingReply && acknowledgement == "HTTP 200",
		PaidOnRetry:     missingReply && acknowledgement == "HTTP 204",
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := d.page.Execute(w, view); err != nil {
		log.Printf("render order: %v", err)
	}
}

func (d *paymentDemo) newOrder(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return
	}
	scenario := r.PostForm.Get("scenario")
	if scenario == "" && r.PostForm.Get("run") == "1" {
		scenario = dropResponse
	}
	if scenario != "" && scenario != dropMessage && scenario != dropResponse && scenario != refundBeforeConfirmation {
		http.Error(w, "Invalid scenario", http.StatusBadRequest)
		return
	}
	id, err := d.store.newDemoOrder(r.Context())
	if err != nil {
		serverError(w, err)
		return
	}
	if scenario != "" {
		o, err := d.store.getOrder(r.Context(), id)
		if err == nil {
			err = d.runScenario(r.Context(), o, scenario)
		}
		if err != nil {
			serverError(w, err)
			return
		}
	}
	http.Redirect(w, r, fmt.Sprintf("/orders/%d", id), http.StatusSeeOther)
}

func (d *paymentDemo) deliver(w http.ResponseWriter, r *http.Request) {
	o, ok := d.loadOrder(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", http.StatusBadRequest)
		return
	}
	scenario := r.PostForm.Get("scenario")
	fault := r.PostForm.Get("fault")
	if scenario == "" && fault == "recover" {
		scenario = dropResponse
	}
	var err error
	switch {
	case scenario == dropMessage || scenario == dropResponse || scenario == refundBeforeConfirmation:
		err = d.runScenario(r.Context(), o, scenario)
	case scenario == "" && (fault == "" || fault == dropMessage || fault == dropResponse):
		_, err = d.recordDelivery(r.Context(), o, fault)
	default:
		http.Error(w, "Invalid scenario", http.StatusBadRequest)
		return
	}
	if err != nil {
		serverError(w, err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/orders/%d", o.OrderID), http.StatusSeeOther)
}

func (d *paymentDemo) runRecovery(ctx context.Context, o order, fault string) error {
	attempt, err := d.recordDelivery(ctx, o, fault)
	if err != nil || attempt.Status != "Unknown" {
		return err
	}
	_, err = d.recordDelivery(ctx, o, "")
	return err
}

func (d *paymentDemo) recordDelivery(ctx context.Context, o order, fault string) (deliveryAttempt, error) {
	request, err := d.notificationRequest(ctx, o.notification, fault)
	if err != nil {
		return deliveryAttempt{}, err
	}
	id, err := d.store.startAttempt(ctx, o.OrderID)
	if err != nil {
		return deliveryAttempt{}, err
	}

	attempt := d.send(request)
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	return attempt, d.store.finishAttempt(recordCtx, id, attempt)
}

func (d *paymentDemo) notificationRequest(ctx context.Context, event notification, fault string) (*http.Request, error) {
	body, err := json.Marshal(event)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, d.webhookURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	if fault != "" {
		request.Header.Set(faultHeader, fault)
	}
	return request, nil
}

func (d *paymentDemo) send(request *http.Request) deliveryAttempt {
	response, err := d.client.Do(request)
	if err != nil {
		return deliveryAttempt{"Unknown", "No response received. The store may have applied the event."}
	}
	defer response.Body.Close()
	result := "Store rejected the request"
	switch response.StatusCode {
	case http.StatusNoContent:
		result = "Confirmation applied"
	case http.StatusOK:
		result = "Duplicate acknowledged"
	case http.StatusInternalServerError:
		result = "Store error. Check order status before retrying."
	}
	return deliveryAttempt{"HTTP " + strconv.Itoa(response.StatusCode), result}
}

func (d *paymentDemo) receive(w http.ResponseWriter, r *http.Request) {
	fault := r.Header.Get(faultHeader)
	if fault == dropMessage {
		panic(http.ErrAbortHandler)
	}
	var event notification
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	if err := decoder.Decode(&event); err != nil {
		http.Error(w, "Invalid notification", http.StatusBadRequest)
		return
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		http.Error(w, "Invalid notification", http.StatusBadRequest)
		return
	}
	var applied bool
	var err error
	switch event.Type {
	case "", "payment.confirmed":
		applied, err = d.store.apply(r.Context(), event)
	case paymentRefunded:
		err = d.store.applyRefund(r.Context(), event)
		applied = err == nil
	default:
		err = errInvalidEvent
	}
	switch {
	case errors.Is(err, errInvalidEvent):
		http.Error(w, "Event does not match the order", http.StatusUnprocessableEntity)
	case err != nil:
		serverError(w, err)
	case !applied:
		w.WriteHeader(http.StatusOK)
	case fault == dropResponse:
		panic(http.ErrAbortHandler)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func serverError(w http.ResponseWriter, err error) {
	log.Printf("payment detective: %v", err)
	http.Error(w, "Internal error", http.StatusInternalServerError)
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "crash-worker" {
		if err := runCrashWorker(os.Args[2:]); err != nil {
			log.Print(err)
			os.Exit(1)
		}
		return
	}

	page, err := template.ParseFiles("index.html")
	if err != nil {
		log.Fatalf("Could not load index.html: %v", err)
	}
	dsn := os.Getenv("PAYMENT_DETECTIVE_DATABASE_URL")
	if dsn == "" {
		log.Fatal("Set PAYMENT_DETECTIVE_DATABASE_URL to your PostgreSQL connection URL")
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		log.Fatal("Invalid PAYMENT_DETECTIVE_DATABASE_URL")
	}
	store, err := openStore(config)
	if err != nil {
		log.Fatalf("Could not initialize PostgreSQL storage: %v", err)
	}
	defer store.db.Close()

	port := os.Getenv("PAYMENT_DETECTIVE_PORT")
	if port == "" {
		port = "8080"
	}
	listener, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", port))
	if err != nil {
		log.Fatal(err)
	}
	addr := listener.Addr().String()
	client := &http.Client{Timeout: 2 * time.Second}
	server := &http.Server{
		Addr:              addr,
		Handler:           newApp(client, "http://"+addr, page, store),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      12 * time.Second,
	}
	log.Printf("Payment Detective: http://%s", server.Addr)
	if err := server.Serve(listener); err != nil {
		log.Print(err)
	}
}
