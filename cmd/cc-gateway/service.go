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

// One goroutine owns the controller. HTTP handlers belong to one instance.
type serviceController struct {
	addr, claude, history, dataDir string
	cacheKeepalive                 time.Duration
	openDashboard                  bool
	instance                       *serviceInstance
}

// openBrowser is replaceable in tests so Serve does not launch a browser.
var openBrowser = tray.OpenURL

type serviceInstance struct {
	addr   string
	server *http.Server
	tasks  *manager.Manager
	cancel context.CancelFunc
	done   chan error
	worker *http.Server
}

func (c *serviceController) Start() error {
	if c.instance != nil {
		return errors.New("service already started")
	}
	listener, err := net.Listen("tcp", c.addr)
	if err != nil {
		return err
	}
	repos, err := web.OpenRecentRepos(c.dataDir)
	if err != nil {
		listener.Close()
		return fmt.Errorf("open recent repositories: %w", err)
	}
	tasks, err := manager.NewWithData(runner.CLI{Path: c.claude}, c.history, c.dataDir)
	if err != nil {
		listener.Close()
		return err
	}
	mux := http.NewServeMux()
	mcp.Register(mux, tasks, c.cacheKeepalive)
	web.Register(mux, tasks, repos)
	ctx, cancel := context.WithCancel(context.Background())
	ip := listener.Addr().(*net.TCPAddr).IP
	workerListener := listener
	if !ip.IsLoopback() {
		workerListener, err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			cancel()
			listener.Close()
			tasks.Close()
			return err
		}
	}
	bin, err := os.Executable()
	if err != nil {
		cancel()
		workerListener.Close()
		listener.Close()
		tasks.Close()
		return err
	}
	tasks.ConfigureWorker("http://"+workerListener.Addr().String(), bin)
	workerMux := mux
	if workerListener != listener {
		workerMux = http.NewServeMux()
		web.RegisterWorker(workerMux, tasks)
	}
	server := &http.Server{
		Handler:           localRequests(mux, ip.IsLoopback()),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		IdleTimeout:       90 * time.Second,
	}
	instance := &serviceInstance{addr: listener.Addr().String(), server: server, tasks: tasks, cancel: cancel, done: make(chan error, 1)}
	if workerListener != listener {
		instance.worker = &http.Server{Handler: localRequests(workerMux, true), BaseContext: server.BaseContext, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second}
		go func() { _ = instance.worker.Serve(workerListener) }()
	}
	c.instance = instance
	go func() {
		err := server.Serve(listener)
		if !errors.Is(err, http.ErrServerClosed) {
			instance.done <- err
		}
		close(instance.done)
	}()
	log.Printf("cc-gateway listening on http://%s", instance.addr)
	return nil
}

func (c *serviceController) Stop() error {
	instance := c.instance
	if instance == nil {
		return nil
	}
	c.instance = nil
	instance.cancel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := instance.server.Shutdown(ctx)
	if err != nil {
		err = errors.Join(err, instance.server.Close())
	}
	if instance.worker != nil {
		err = errors.Join(err, instance.worker.Shutdown(ctx))
		_ = instance.worker.Close()
	}
	instance.tasks.Close()
	<-instance.done
	return err
}

func (c *serviceController) Restart() error {
	if err := c.Stop(); err != nil {
		return err
	}
	return c.Start()
}

func (c *serviceController) Serve(ctx context.Context) error {
	if err := c.Start(); err != nil {
		return err
	}
	if c.openDashboard {
		if err := openBrowser(tray.DashboardURL(c.instance.addr)); err != nil {
			log.Print(err)
		}
	}
	select {
	case err := <-c.instance.done:
		return errors.Join(err, c.Stop())
	case <-ctx.Done():
		return c.Stop()
	}
}

func runDesktop(ctx context.Context, service *serviceController, silent bool) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	model := tray.NewModel(service.addr)
	commands := make(chan tray.Action, 1)
	worker := make(chan error, 1)
	go func() {
		publish := func(err error) {
			if err != nil {
				log.Printf("service: %v", err)
				model.Set(tray.Failed, service.addr)
				return
			}
			model.Set(tray.Running, service.instance.addr)
		}
		publish(service.Start())
		for {
			var done <-chan error
			if service.instance != nil {
				done = service.instance.done
			}
			select {
			case <-ctx.Done():
				worker <- service.Stop()
				return
			case err := <-done:
				publish(errors.Join(err, service.Stop(), errors.New("HTTP service stopped")))
			case action := <-commands:
				if action == tray.Quit {
					worker <- service.Stop()
					cancel()
					return
				}
				model.Set(tray.Restarting, model.Snapshot().Addr)
				publish(service.Restart())
			}
		}
	}()
	err := tray.Run(ctx, model, commands, silent)
	cancel()
	return errors.Join(err, <-worker)
}
