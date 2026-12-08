package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, input io.Reader, output io.Writer) error {
	flags := flag.NewFlagSet("payment-check", flag.ContinueOnError)
	postURL := flags.String("post", "", "local POST URL to create a record")
	countURL := flags.String("count", "", "local GET URL returning the JSON count for this operation")
	key := flags.String("key", "", "value for the Idempotency-Key header")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || strings.TrimSpace(*key) == "" || !localURL(*postURL) || !localURL(*countURL) {
		return errors.New("provide -post and -count HTTP URLs on a loopback IP and a non-empty -key")
	}

	const maxPayload = 1 << 20
	body, err := io.ReadAll(io.LimitReader(input, maxPayload+1))
	if err != nil {
		return fmt.Errorf("read request body: %w", err)
	}
	if len(body) > maxPayload || !json.Valid(body) {
		return errors.New("standard input must contain JSON of at most 1 MiB")
	}

	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport: transport,
		Timeout:   5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	if err := expectCount(client, *countURL, 0, "before delivery", output); err != nil {
		return err
	}

	if err := loseFirstResponse(client, *postURL, *key, body, output); err != nil {
		return err
	}
	if err := expectCount(client, *countURL, 1, "before retry", output); err != nil {
		return err
	}

	status, err := post(client, *postURL, *key, body)
	if err != nil {
		return fmt.Errorf("retry: %w", err)
	}
	fmt.Fprintf(output, "Client: retry received HTTP %d\n", status)
	if status < 200 || status >= 300 {
		return fmt.Errorf("retry returned HTTP %d, expected a successful response", status)
	}
	return expectCount(client, *countURL, 1, "after retry", output)
}

func localURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "http" && u.User == nil && u.Fragment == "" &&
		net.ParseIP(u.Hostname()).IsLoopback()
}

func post(client *http.Client, target, key string, body []byte) (int, error) {
	req, err := http.NewRequest(http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.GetBody = nil // Disable implicit retries by the HTTP transport.
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", key)
	response, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	_, err = io.Copy(io.Discard, response.Body)
	return response.StatusCode, err
}

func loseFirstResponse(client *http.Client, target, key string, body []byte, output io.Writer) error {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("start local response relay: %w", err)
	}

	type delivery struct {
		status int
		err    error
	}
	first := make(chan delivery, 1)
	server := &http.Server{
		ReadHeaderTimeout: time.Second,
		Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			status, err := post(client, target, key, body)
			first <- delivery{status, err}
			panic(http.ErrAbortHandler)
		}),
	}
	defer server.Close()
	go server.Serve(listener)

	trigger, err := http.NewRequest(http.MethodPost, "http://"+listener.Addr().String(), nil)
	if err != nil {
		return err
	}
	// The relay needs enough time to observe the upstream client's own timeout.
	relayClient := &http.Client{Transport: client.Transport, Timeout: client.Timeout + time.Second}
	response, err := relayClient.Do(trigger)
	if err == nil {
		response.Body.Close()
		return errors.New("relay returned a response instead of dropping it")
	}
	if !errors.Is(err, io.EOF) {
		return fmt.Errorf("wait for dropped response: %w", err)
	}
	select {
	case delivered := <-first:
		if delivered.err != nil {
			return fmt.Errorf("first delivery failed upstream: %w", delivered.err)
		}
		if delivered.status < 200 || delivered.status >= 300 {
			return fmt.Errorf("first delivery returned HTTP %d upstream", delivered.status)
		}
		fmt.Fprintf(output, "Service: first delivery returned HTTP %d\nClient: first response lost\n", delivered.status)
		return nil
	default:
		return errors.New("relay closed before confirming the first delivery")
	}
}

func expectCount(client *http.Client, target string, want int, stage string, output io.Writer) error {
	response, err := client.Get(target)
	if err != nil {
		return fmt.Errorf("check count %s: %w", stage, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("count %s: HTTP %d, expected HTTP 200", stage, response.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(response.Body, 1025))
	if err != nil {
		return fmt.Errorf("read count %s: %w", stage, err)
	}
	var count *int
	if len(body) > 1024 || json.Unmarshal(body, &count) != nil || count == nil || *count < 0 {
		return fmt.Errorf("count %s must be a non-negative JSON integer", stage)
	}
	fmt.Fprintf(output, "Service: %d record(s) %s\n", *count, stage)
	if *count != want {
		return fmt.Errorf("count %s: found %d, expected %d", stage, *count, want)
	}
	return nil
}
