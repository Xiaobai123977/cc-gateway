package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"cc-gateway/internal/manager"
	"cc-gateway/internal/mcp"
	"cc-gateway/internal/runner"
	"cc-gateway/internal/web"
)

const defaultAddr = "127.0.0.1:8765"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil && !errors.Is(err, flag.ErrHelp) {
		log.Print(err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) > 0 && args[0] == "mcp-stdio" {
		flags := flag.NewFlagSet("cc-gateway mcp-stdio", flag.ContinueOnError)
		addr := flags.String("addr", defaultAddr, "daemon address")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 0 {
			return errors.New("unexpected argument to mcp-stdio")
		}
		return bridge(ctx, *addr)
	}
	flags := flag.NewFlagSet("cc-gateway", flag.ContinueOnError)
	addr := flags.String("addr", defaultAddr, "HTTP listen address")
	claude := flags.String("claude", "", "path to the Claude Code executable")
	history := flags.String("history", "", "optional local JSONL history file")
	dataDir := flags.String("data-dir", "", "daemon data directory (default: cc-gateway in the user config directory)")
	version := flags.Bool("version", false, "print the version")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected argument (use --help)")
	}
	if *version {
		fmt.Println(mcp.Version)
		return nil
	}
	if *dataDir == "" {
		configDir, err := os.UserConfigDir()
		if err != nil {
			return fmt.Errorf("resolve data directory (override with --data-dir): %w", err)
		}
		*dataDir = filepath.Join(configDir, "cc-gateway")
	}
	return serve(ctx, *addr, *claude, *history, *dataDir)
}

func serve(ctx context.Context, addr, claude, history, dataDir string) error {
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer listener.Close()
	repos, err := web.OpenRecentRepos(dataDir)
	if err != nil {
		return fmt.Errorf("open recent repositories: %w", err)
	}
	tasks, err := manager.New(runner.CLI{Path: claude}, history)
	if err != nil {
		return err
	}
	defer tasks.Close()

	mux := http.NewServeMux()
	mcp.Register(mux, tasks)
	web.Register(mux, tasks, repos)
	ip := listener.Addr().(*net.TCPAddr).IP
	server := &http.Server{
		Handler:           localRequests(mux, ip.IsLoopback()),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		IdleTimeout:       90 * time.Second,
	}
	errs := make(chan error, 1)
	go func() { errs <- server.Serve(listener) }()
	log.Printf("cc-gateway listening on http://%s", listener.Addr())
	select {
	case err := <-errs:
		return err
	case <-ctx.Done():
		tasks.Close()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			_ = server.Close()
			return err
		}
		return nil
	}
}

func localRequests(next http.Handler, loopback bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if loopback {
			host, _, err := net.SplitHostPort(r.Host)
			if err != nil {
				host = strings.Trim(r.Host, "[]")
			}
			ip := net.ParseIP(host)
			if !strings.EqualFold(host, "localhost") && !ip.IsLoopback() {
				http.Error(w, "Invalid Host", http.StatusForbidden)
				return
			}
		}
		for _, origin := range r.Header.Values("Origin") {
			u, err := url.Parse(origin)
			if err != nil || u == nil || u.Scheme != "http" || u.User != nil ||
				!strings.EqualFold(u.Host, r.Host) || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
				http.Error(w, "Invalid Origin", http.StatusForbidden)
				return
			}
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}
