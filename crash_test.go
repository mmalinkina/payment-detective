package main

import (
	"context"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCrashWorkerRecovery(t *testing.T) {
	config := testDatabase(t)
	storage, err := openStore(config)
	if err != nil {
		t.Fatal(err)
	}
	defer storage.db.Close()

	dsn := os.Getenv("PAYMENT_DETECTIVE_TEST_DATABASE_URL")
	schema := config.RuntimeParams["search_path"]
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal("invalid PostgreSQL test URL")
		}
		query := u.Query()
		query.Set("search_path", schema)
		u.RawQuery = query.Encode()
		dsn = u.String()
	} else {
		dsn += " search_path=" + schema
	}
	t.Setenv("PAYMENT_DETECTIVE_DATABASE_URL", dsn)

	binary := filepath.Join(t.TempDir(), "payment-detective")
	buildCtx, cancelBuild := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancelBuild()
	if output, err := exec.CommandContext(buildCtx, "go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build payment worker: %v\n%s", err, output)
	}

	for _, test := range []struct {
		mode       string
		crashExit  int
		afterCrash int
		retryExit  int
	}{
		{mode: "before", crashExit: exitBeforeCommit, afterCrash: 0, retryExit: 0},
		{mode: "after", crashExit: exitAfterCommit, afterCrash: 1, retryExit: exitDuplicate},
	} {
		t.Run(test.mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			id, err := storage.newDemoOrder(ctx)
			if err != nil {
				t.Fatal(err)
			}
			run := func(mode string, wantExit int) {
				t.Helper()
				output, err := exec.CommandContext(ctx, binary, "crash-worker", mode, strconv.Itoa(id)).CombinedOutput()
				var exited *exec.ExitError
				switch {
				case err == nil && wantExit == 0:
					return
				case errors.As(err, &exited) && exited.ExitCode() == wantExit:
					return
				default:
					t.Fatalf("%s worker: wanted exit %d, got %v\n%s", mode, wantExit, err, output)
				}
			}
			check := func(stage string, want int) {
				t.Helper()
				o, err := storage.getOrder(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				if o.Applied != want || o.Paid != (want == 1) {
					t.Fatalf("%s: got %d records and paid=%t, want %d records and paid=%t",
						stage, o.Applied, o.Paid, want, want == 1)
				}
			}

			run(test.mode, test.crashExit)
			check("after crash", test.afterCrash)
			run("retry", test.retryExit)
			check("after retry", 1)
		})
	}
}
