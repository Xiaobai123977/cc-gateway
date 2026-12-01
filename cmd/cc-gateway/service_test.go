package main

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestServiceRestartReusesPortAndClosesSSE(t *testing.T) {
	c := &serviceController{addr: "127.0.0.1:0", dataDir: t.TempDir()}
	t.Cleanup(func() { _ = c.Stop() })
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	if err := c.Start(); err == nil {
		t.Fatal("Start accepted a second instance")
	}
	first := c.instance
	c.addr = first.addr
	client := &http.Client{Timeout: 4 * time.Second}
	url := "http://" + c.addr
	events, err := client.Get(url + "/api/events")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = events.Body.Close() })
	reader := bufio.NewReader(events.Body)
	if line, err := reader.ReadString('\n'); err != nil || line != "event: tasks\n" {
		t.Fatalf("first SSE frame: %q, %v", line, err)
	}
	if err := c.Restart(); err != nil {
		t.Fatal(err)
	}
	if c.instance == first || c.instance.addr != first.addr {
		t.Fatalf("restart did not replace the service at %s", first.addr)
	}
	if _, err := reader.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.ReadByte(); err == nil {
		t.Fatal("old stream remained open")
	}
	healthy, err := client.Get(url + "/api/topology/repos")
	if err != nil {
		t.Fatal(err)
	}
	healthy.Body.Close()
	if healthy.StatusCode != http.StatusOK {
		t.Fatalf("restarted server returned HTTP %d", healthy.StatusCode)
	}
	if err := c.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := c.Stop(); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", first.addr)
	if err != nil {
		t.Fatalf("stop did not release %s: %v", first.addr, err)
	}
	listener.Close()
}

func TestServeOpensDashboardWhenRequested(t *testing.T) {
	c := &serviceController{addr: "127.0.0.1:0", dataDir: t.TempDir(), openDashboard: true}
	previous := openBrowser
	opened := make(chan string, 1)
	openBrowser = func(address string) error {
		opened <- address
		return nil
	}
	t.Cleanup(func() { openBrowser = previous })
	t.Cleanup(func() { _ = c.Stop() })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.Serve(ctx) }()
	select {
	case address := <-opened:
		if !strings.HasPrefix(address, "http://127.0.0.1:") {
			t.Fatalf("opened %q, want the dashboard URL", address)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("dashboard was not opened")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestServiceCanRetryAfterBindFailure(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	c := &serviceController{addr: listener.Addr().String(), dataDir: t.TempDir()}
	t.Cleanup(func() { _ = c.Stop() })
	if err := c.Start(); err == nil || c.instance != nil {
		t.Fatalf("expected a bind failure without a live instance, got %v", err)
	}
	listener.Close()
	if err := c.Restart(); err != nil {
		t.Fatal(err)
	}
}
