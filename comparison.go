package main

import (
	"fmt"
	"log"
	"net/http"
	"strconv"
)

type comparison struct {
	ID        int64
	Naive     int
	Protected int
}

func (d *paymentDemo) showComparison(w http.ResponseWriter, r *http.Request) {
	var result comparison
	if r.PathValue("id") != "" {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		result.ID = id
		err = d.store.db.QueryRowContext(r.Context(), `
			SELECT COUNT(*) FILTER (WHERE NOT protected), COUNT(*) FILTER (WHERE protected)
			FROM comparison_payments WHERE run_id = $1`, id).Scan(&result.Naive, &result.Protected)
		if err != nil {
			serverError(w, err)
			return
		}
		if result.Naive == 0 {
			http.NotFound(w, r)
			return
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := d.page.ExecuteTemplate(w, "comparison", result); err != nil {
		log.Printf("render comparison: %v", err)
	}
}

func (d *paymentDemo) startComparison(w http.ResponseWriter, r *http.Request) {
	var id int64
	err := d.store.db.QueryRowContext(r.Context(), `
		WITH run AS (SELECT nextval('comparison_ids') AS id),
		recorded AS (
			INSERT INTO comparison_payments (run_id, protected, delivery)
			SELECT id, mode.protected, 1 FROM run CROSS JOIN (VALUES (TRUE), (FALSE)) AS mode(protected)
		)
		SELECT id FROM run`).Scan(&id)
	if err != nil {
		serverError(w, err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/compare/%d", id), http.StatusSeeOther)
}

func (d *paymentDemo) retryComparison(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	// Reuse the initial run ID as the event ID. The partial unique index
	// suppresses the protected duplicate. The primary key prevents a repeated
	// form submission from creating another simulated delivery.
	_, err = d.store.db.ExecContext(r.Context(), `
		INSERT INTO comparison_payments (run_id, protected, delivery)
		SELECT run_id, protected, 2 FROM comparison_payments
		WHERE run_id = $1 AND delivery = 1
		ON CONFLICT DO NOTHING`, id)
	if err != nil {
		serverError(w, err)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/compare/%d", id), http.StatusSeeOther)
}
