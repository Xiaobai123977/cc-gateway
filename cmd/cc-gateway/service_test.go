package main

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestServeSharesListenerAndClosesSSE(t *testing.T) {
	options := serviceOptions{addr: "0.0.0.0:0", dataDir: t.TempDir(), openDashboard: true}
	opened := make(chan string, 1)
	previous := openBrowser
	openBrowser = func(address string) error {
		opened <- address
		return nil
	}
	defer func() { openBrowser = previous }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- serve(ctx, options) }()
	var dashboard string
	select {
	case dashboard = <-opened:
	case err := <-done:
		t.Fatalf("gateway closed before opening the dashboard: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("dashboard was not opened")
	}
	address, err := url.Parse(dashboard)
	if err != nil || !net.ParseIP(address.Hostname()).IsLoopback() || address.Port() == "0" {
		t.Fatalf("invalid dashboard URL %q: %v", dashboard, err)
	}
	client := &http.Client{Timeout: 4 * time.Second}
	worker, err := client.Post(dashboard+"api/worker/task/submit", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	worker.Body.Close()
	if worker.StatusCode != http.StatusUnauthorized {
		t.Fatalf("worker route returned %s, want credentials required", worker.Status)
	}
	events, err := client.Get(dashboard + "api/events")
	if err != nil {
		t.Fatal(err)
	}
	defer events.Body.Close()
	reader := bufio.NewReader(events.Body)
	for _, prefix := range []string{"event: tasks\n", "data: ", "\n"} {
		line, err := reader.ReadString('\n')
		if err != nil || !strings.HasPrefix(line, prefix) {
			t.Fatalf("SSE frame: %q, %v", line, err)
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := reader.ReadByte(); err == nil {
		t.Fatal("SSE stream remained open")
	}
	listener, err := net.Listen("tcp", address.Host)
	if err != nil {
		t.Fatalf("stop did not release %s: %v", address.Host, err)
	}
	listener.Close()
}

func TestSpecificListenAddressAllowsLoopback(t *testing.T) {
	selected := &net.TCPAddr{IP: net.ParseIP("192.0.2.1")}
	listener, err := listenGateway(selected)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: localRequests(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), selected)}
	go func() { _ = server.Serve(listener) }()
	defer server.Close()
	client := &http.Client{Timeout: 3 * time.Second}
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	response, err := client.Get("http://127.0.0.1:" + port)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("loopback request returned %s", response.Status)
	}
	for _, test := range []struct {
		ip   string
		code int
	}{
		{"192.0.2.1", http.StatusNoContent},
		{"192.0.2.2", http.StatusForbidden},
	} {
		req := httptest.NewRequest(http.MethodGet, "http://"+test.ip+"/", nil)
		ctx := context.WithValue(req.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.ParseIP(test.ip)})
		rec := httptest.NewRecorder()
		server.Handler.ServeHTTP(rec, req.WithContext(ctx))
		if rec.Code != test.code {
			t.Errorf("destination %s returned %d, want %d", test.ip, rec.Code, test.code)
		}
	}
}

func TestServeReturnsBindFailure(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := serve(ctx, serviceOptions{addr: listener.Addr().String(), dataDir: t.TempDir()}); err == nil {
		t.Fatal("gateway started on an occupied port")
	}
}

func TestLocalOrigin(t *testing.T) {
	handler := localRequests(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	for _, test := range []struct {
		host, origin string
		code         int
	}{
		{"127.0.0.1:8765", "", 204},
		{"localhost:8765", "http://localhost:8765", 204},
		{"127.0.0.1:8765", "http://example.com", 403},
		{"example.com:8765", "", 403},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "http://"+test.host+"/", nil)
		if test.origin != "" {
			req.Header.Set("Origin", test.origin)
		}
		handler.ServeHTTP(rec, req)
		if rec.Code != test.code {
			t.Errorf("%+v: status %d", test, rec.Code)
		}
	}
}
