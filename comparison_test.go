package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestComparisonShowsDuplicateOnlyWithoutProtection(t *testing.T) {
	storage, err := openStore(testDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	defer storage.db.Close()
	app := testApp(t, storage)

	request := func(method, path string) *httptest.ResponseRecorder {
		t.Helper()
		response := httptest.NewRecorder()
		app.ServeHTTP(response, httptest.NewRequest(method, path, nil))
		return response
	}
	started := request(http.MethodPost, "/compare")
	path := started.Header().Get("Location")
	if started.Code != http.StatusSeeOther || !strings.HasPrefix(path, "/compare/") {
		t.Fatalf("start: status %d, location %q", started.Code, path)
	}
	before := request(http.MethodGet, path)
	if before.Code != http.StatusOK || strings.Count(before.Body.String(), "1 payment record") != 2 {
		t.Fatalf("expected one record on each side before the retry: HTTP %d", before.Code)
	}
	for i := 0; i < 2; i++ {
		if retry := request(http.MethodPost, path+"/retry"); retry.Code != http.StatusSeeOther {
			t.Fatalf("retry: HTTP %d", retry.Code)
		}
	}
	after := request(http.MethodGet, path)
	body := after.Body.String()
	if after.Code != http.StatusOK || !strings.Contains(body, "2 payment records") ||
		!strings.Contains(body, "1 payment record") || !strings.Contains(body, "Second delivery complete") {
		t.Fatalf("expected two records without protection and one with it: HTTP %d", after.Code)
	}
}
