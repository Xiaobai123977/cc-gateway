package tray

import "testing"

func TestDashboardURL(t *testing.T) {
	for addr, want := range map[string]string{
		"127.0.0.1:8765": "http://127.0.0.1:8765/",
		"0.0.0.0:8765":   "http://127.0.0.1:8765/",
		"[::]:8765":      "http://[::1]:8765/",
		"[::1]:8765":     "http://[::1]:8765/",
		":8765":          "http://127.0.0.1:8765/",
	} {
		if got := DashboardURL(addr); got != want {
			t.Errorf("%s gave %s, want %s", addr, got, want)
		}
	}
}
