package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"time"

	"cc-gateway/internal/manager"
	"cc-gateway/internal/mcp"
	"cc-gateway/internal/runner"
	"cc-gateway/internal/tray"
	"cc-gateway/internal/web"
)

type serviceOptions struct {
	addr, claude, history, dataDir string
	cacheKeepalive                 time.Duration
	desktop, openDashboard         bool
}

var openBrowser = tray.OpenURL

func serve(ctx context.Context, options serviceOptions) error {
	requested, err := net.ResolveTCPAddr("tcp", options.addr)
	if err != nil {
		return err
	}
	listener, err := listenGateway(requested)
	if err != nil {
		return err
	}
	defer listener.Close()

	bin, err := os.Executable()
	if err != nil {
		return err
	}
	repos, err := web.OpenRecentRepos(options.dataDir)
	if err != nil {
		return fmt.Errorf("open recent repositories: %w", err)
	}
	tasks, err := manager.NewWithData(runner.CLI{Path: options.claude}, options.history, options.dataDir)
	if err != nil {
		return err
	}
	defer tasks.Close()

	bound := listener.Addr().(*net.TCPAddr)
	tasks.ConfigureWorker(tray.DashboardURL(bound.String()), bin)
	dashboard := tray.DashboardURL((&net.TCPAddr{IP: requested.IP, Port: bound.Port, Zone: requested.Zone}).String())
	if requested.IP.IsUnspecified() || requested.IP == nil {
		dashboard = tray.DashboardURL(bound.String())
	}
	showDashboard := func() {
		if err := openBrowser(dashboard); err != nil {
			log.Print(err)
		}
	}

	mux := http.NewServeMux()
	mcp.Register(mux, tasks, options.cacheKeepalive)
	web.Register(mux, tasks, repos)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	server := &http.Server{
		Handler:           localRequests(mux, requested),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		IdleTimeout:       90 * time.Second,
	}
	done := make(chan error, 1)
	go func() {
		done <- server.Serve(listener)
		cancel()
	}()
	log.Printf("cc-gateway listening on %s", dashboard)

	if options.desktop {
		err = tray.Run(ctx, showDashboard, options.openDashboard)
	} else {
		if options.openDashboard {
			showDashboard()
		}
		<-ctx.Done()
	}
	cancel()
	stopCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	if shutdownErr := server.Shutdown(stopCtx); shutdownErr != nil {
		err = errors.Join(err, shutdownErr, server.Close())
	}
	if serveErr := <-done; !errors.Is(serveErr, http.ErrServerClosed) {
		err = errors.Join(err, serveErr)
	}
	return err
}

func listenGateway(addr *net.TCPAddr) (*net.TCPListener, error) {
	if addr.IP == nil || addr.IP.IsUnspecified() || addr.IP.IsLoopback() {
		return net.ListenTCP("tcp", addr)
	}
	// A wildcard socket can receive both the selected address and loopback
	// on one port. localRequests checks the actual destination of each request.
	network := "tcp6"
	if addr.IP.To4() != nil {
		network = "tcp4"
	}
	return net.ListenTCP(network, &net.TCPAddr{Port: addr.Port})
}
