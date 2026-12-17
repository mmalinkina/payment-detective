package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestCheckDetectsDuplicateOrder(t *testing.T) {
	for _, deduplicates := range []bool{true, false} {
		t.Run(fmt.Sprint(deduplicates), func(t *testing.T) {
			var mu sync.Mutex
			count := 0
			attempts := 0
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if r.Method == http.MethodGet {
					fmt.Fprintln(w, count)
					return
				}
				attempts++
				body, _ := io.ReadAll(r.Body)
				if string(body) != `{"order":"842"}` || r.Header.Get("Idempotency-Key") != "order-842" {
					t.Error("attempt did not preserve the body and idempotency key")
				}
				if !deduplicates || count == 0 {
					count++
				}
				w.WriteHeader(http.StatusCreated)
			}))
			defer api.Close()

			var output bytes.Buffer
			err := run([]string{"-post", api.URL + "/orders", "-count", api.URL + "/orders/count",
				"-key", "order-842"}, strings.NewReader(`{"order":"842"}`), &output)
			if (err == nil) != deduplicates {
				t.Fatalf("unexpected result: %v\n%s", err, output.String())
			}
			if !deduplicates && !strings.Contains(err.Error(), "found 2") {
				t.Fatalf("unexpected failure: %v", err)
			}
			if !strings.Contains(output.String(), "response lost") || !strings.Contains(output.String(), "after retry") {
				t.Fatalf("missing attempt history: %s", output.String())
			}
			mu.Lock()
			defer mu.Unlock()
			if attempts != 2 {
				t.Fatalf("got %d attempts, want 2", attempts)
			}
		})
	}
}

func TestCheckRejectsInvalidInputBeforeSending(t *testing.T) {
	args := []string{"-post", "http://127.0.0.1:1/orders", "-count", "http://127.0.0.1:1/count", "-key", "order-842"}
	for _, body := range []string{"{", strings.Repeat(" ", 1<<20) + "0"} {
		err := run(args, strings.NewReader(body), io.Discard)
		if err == nil || !strings.Contains(err.Error(), "standard input must contain JSON") {
			t.Fatalf("run returned %v, want input validation error", err)
		}
	}
}

func TestCheckRequiresFreshOrder(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("sent %s for an order that already exists", r.Method)
		}
		fmt.Fprintln(w, 1)
	}))
	defer api.Close()

	err := run([]string{"-post", api.URL, "-count", api.URL, "-key", "existing"}, strings.NewReader("{}"), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "before delivery: found 1, expected 0") {
		t.Fatalf("run returned %v, want existing-order error", err)
	}
}

func TestCheckCountRequiresNonNegativeInteger(t *testing.T) {
	for name, body := range map[string]string{
		"null": "null", "negative": "-1", "decimal": "1.5",
		"trailing JSON": "1 2", "oversized": strings.Repeat(" ", 1024) + "0",
	} {
		t.Run(name, func(t *testing.T) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, body)
			}))
			defer api.Close()

			err := expectCount(api.Client(), api.URL, 0, "before delivery", io.Discard)
			if err == nil || !strings.Contains(err.Error(), "non-negative JSON integer") {
				t.Fatalf("expectCount returned %v, want response validation error", err)
			}
		})
	}
}

func TestLocalURLSupportsIPv4AndIPv6(t *testing.T) {
	for _, address := range []string{"http://127.0.0.1:8080/count", "http://[::1]:8080/count"} {
		if !localURL(address) {
			t.Errorf("rejected loopback URL %s", address)
		}
	}
	for _, address := range []string{"http://localhost/count", "https://127.0.0.1/count", "http://127.0.0.1/count#fragment"} {
		if localURL(address) {
			t.Errorf("accepted unsupported URL %s", address)
		}
	}
}
