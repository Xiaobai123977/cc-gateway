package main

import (
	"context"
	"errors"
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
	"cc-gateway/internal/workerapi"
)

type serviceOptions struct {
	addr, agent, model, thoughtLevel, mode, history, dataDir, worktreeDir string
	cacheKeepalive                                                        time.Duration
	desktop, openDashboard                                                bool
}

var openBrowser = tray.OpenURL

func serve(ctx context.Context, options serviceOptions) error {
	requested, err := net.ResolveTCPAddr("tcp", options.addr)
	if err != nil {
		return err
	}
	listener, err := net.ListenTCP("tcp", requested)
	if err != nil {
		return err
	}
	defer listener.Close()

	bin, err := os.Executable()
	if err != nil {
		return err
	}
	tasks, err := manager.New(runner.ACP{
		Command:             options.agent,
		DefaultModel:        options.model,
		DefaultThoughtLevel: options.thoughtLevel,
		DefaultMode:         options.mode,
		ClientVersion:       mcp.Version,
	}, options.history, options.dataDir)
	if err != nil {
		return err
	}
	defer tasks.Close()

	bound := listener.Addr().(*net.TCPAddr)
	tasks.ConfigureWorker(tray.DashboardURL(bound.String()), bin)
	if options.worktreeDir != "" {
		tasks.ConfigureWorktreeDir(options.worktreeDir)
	}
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
	workerapi.Register(mux, tasks)
	web.Register(mux, tasks)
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
