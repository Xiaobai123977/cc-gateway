package tray

import (
	"net"
	"net/url"
)

func DashboardURL(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err == nil {
		switch host {
		case "", "0.0.0.0":
			host = "127.0.0.1"
		case "::":
			host = "::1"
		}
		addr = net.JoinHostPort(host, port)
	}
	return (&url.URL{Scheme: "http", Host: addr, Path: "/"}).String()
}
