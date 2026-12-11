package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	exitBeforeCommit = 71
	exitAfterCommit  = 72
	exitDuplicate    = 73
)

type crashResult struct {
	Label        string
	OrderID      int
	AfterCrash   int
	AfterRetry   int
	RetryApplied bool
}

func (d *paymentDemo) showCrashExperiment(w http.ResponseWriter, _ *http.Request) {
	d.renderCrashExperiment(w, nil)
}

func (d *paymentDemo) runCrashExperiment(w http.ResponseWriter, r *http.Request) {
	mode := []struct {
		name  string
		label string
		exit  int
	}{
		{"before", "Before COMMIT", exitBeforeCommit},
		{"after", "After COMMIT", exitAfterCommit},
	}
	results := make([]crashResult, 0, len(mode))
	for _, experiment := range mode {
		result, err := d.runCrashCase(r.Context(), experiment.name, experiment.exit)
		if err != nil {
			serverError(w, err)
			return
		}
		result.Label = experiment.label
		results = append(results, result)
	}
	d.renderCrashExperiment(w, results)
}

func (d *paymentDemo) runCrashCase(ctx context.Context, mode string, expectedExit int) (crashResult, error) {
	id, err := d.store.newDemoOrder(ctx)
	if err != nil {
		return crashResult{}, err
	}
	exit, err := runPaymentProcess(ctx, mode, id)
	if err != nil {
		return crashResult{}, err
	}
	if exit != expectedExit {
		return crashResult{}, fmt.Errorf("worker for %s exited with %d, expected %d", mode, exit, expectedExit)
	}
	crashed, err := d.store.getOrder(ctx, id)
	if err != nil {
		return crashResult{}, err
	}

	exit, err = runPaymentProcess(ctx, "retry", id)
	if err != nil {
		return crashResult{}, err
	}
	if exit != 0 && exit != exitDuplicate {
		return crashResult{}, fmt.Errorf("retry exited with %d", exit)
	}
	retried, err := d.store.getOrder(ctx, id)
	if err != nil {
		return crashResult{}, err
	}

	return crashResult{
		OrderID: id, AfterCrash: crashed.Applied, AfterRetry: retried.Applied, RetryApplied: exit == 0,
	}, nil
}

func runPaymentProcess(ctx context.Context, mode string, id int) (int, error) {
	binary, err := os.Executable()
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, binary, "crash-worker", mode, strconv.Itoa(id)).CombinedOutput()
	if err == nil {
		return 0, nil
	}
	var exited *exec.ExitError
	if errors.As(err, &exited) {
		switch exited.ExitCode() {
		case exitBeforeCommit, exitAfterCommit, exitDuplicate:
			return exited.ExitCode(), nil
		}
	}
	return 0, fmt.Errorf("payment worker %s: %w: %s", mode, err, output)
}

func runCrashWorker(args []string) error {
	if len(args) != 2 {
		return errors.New("expected a crash mode and order ID")
	}
	mode := args[0]
	if mode != "before" && mode != "after" && mode != "retry" {
		return errors.New("invalid crash mode")
	}
	id, err := strconv.Atoi(args[1])
	if err != nil {
		return err
	}
	config, err := pgx.ParseConfig(os.Getenv("PAYMENT_DETECTIVE_DATABASE_URL"))
	if err != nil {
		return errors.New("invalid PAYMENT_DETECTIVE_DATABASE_URL")
	}
	storage, err := openStore(config)
	if err != nil {
		return err
	}
	defer storage.db.Close()

	ctx := context.Background()
	order, err := storage.getOrder(ctx, id)
	if err != nil {
		return err
	}
	var beforeCommit func()
	if mode == "before" {
		// os.Exit skips deferred rollback and connection cleanup.
		beforeCommit = func() { os.Exit(exitBeforeCommit) }
	}
	applied, err := storage.applyPayment(ctx, order.notification, beforeCommit)
	if err != nil {
		return err
	}
	if mode == "after" && applied {
		os.Exit(exitAfterCommit)
	}
	if !applied {
		os.Exit(exitDuplicate)
	}
	return nil
}

func (d *paymentDemo) renderCrashExperiment(w http.ResponseWriter, results []crashResult) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := d.page.ExecuteTemplate(w, "crash", results); err != nil {
		log.Printf("render crash experiment: %v", err)
	}
}
