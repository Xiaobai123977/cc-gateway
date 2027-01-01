package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"time"

	"cc-gateway/internal/mcp"
	"cc-gateway/internal/runner"
	"cc-gateway/internal/tray"
)

const defaultAddr = "127.0.0.1:8765"

func main() {
	tray.AttachConsole()
	ctx, stop := signal.NotifyContext(context.Background(), shutdownSignals()...)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil && !errors.Is(err, flag.ErrHelp) {
		log.Print(err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) > 0 && args[0] == "worker" {
		return workerCLI(ctx, args[1:], os.Stdout)
	}
	if len(args) > 0 && args[0] == "topology" {
		return topologyCLI(ctx, args[1:], os.Stdout, true)
	}
	flags := flag.NewFlagSet("cc-gateway", flag.ContinueOnError)
	addr := flags.String("addr", defaultAddr, "HTTP listen address")
	agent := flags.String("agent", runner.DefaultCommand, "ACP agent command to launch")
	model := flags.String("model", "", "optional default ACP model ID")
	thoughtLevel := flags.String("thought-level", "", "optional default ACP thought/reasoning effort")
	mode := flags.String("mode", "", "optional default ACP session mode")
	history := flags.String("history", "", "optional local JSONL history file")
	dataDir := flags.String("data-dir", "", "override the daemon data directory")
	worktreeDir := flags.String("worktree-dir", "", "optional base directory for isolated Git worktrees (overrides CC_GATEWAY_WORKTREE_DIR)")
	cacheKeepalive := flags.Int64("cache-keepalive-sec", int64(mcp.DefaultCacheKeepalive/time.Second), "return from wait after this many seconds to refresh the model cache (0 disables)")
	noTray := flags.Bool("no-tray", false, "run in the terminal without the tray icon")
	silent := flags.Bool("silent", false, "skip opening the dashboard when the tray starts")
	open := flags.Bool("open", false, "open the dashboard in the default browser after starting")
	version := flags.Bool("version", false, "print the version")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected argument (use --help)")
	}
	if *cacheKeepalive < 0 || *cacheKeepalive > math.MaxInt64/int64(time.Second) {
		return errors.New("cache-keepalive-sec must be a nonnegative duration in seconds")
	}
	if *version {
		fmt.Println(mcp.Version)
		return nil
	}
	desktop := tray.Available && !*noTray
	if desktop {
		release, exists, err := tray.Claim(*addr)
		if err != nil {
			return err
		}
		if exists {
			return tray.OpenURL(tray.DashboardURL(*addr))
		}
		defer release()
	}
	options := serviceOptions{
		addr: *addr, agent: *agent, model: *model, thoughtLevel: *thoughtLevel, mode: *mode,
		history: *history, worktreeDir: *worktreeDir,
		cacheKeepalive: time.Duration(*cacheKeepalive) * time.Second,
		desktop:        desktop, openDashboard: *open,
	}
	if !desktop {
		return serve(ctx, options)
	}
	dir, err := dataDirectory(*dataDir)
	if err != nil {
		return fmt.Errorf("resolve data directory (override with --data-dir): %w", err)
	}
	options.openDashboard = !*silent
	logFile, err := openLog(dir, 2<<20)
	if err != nil {
		return fmt.Errorf("open tray log: %w", err)
	}
	previousLog := log.Writer()
	defer logFile.Close()
	defer log.SetOutput(previousLog)
	log.SetOutput(logFile)
	err = serve(ctx, options)
	if err != nil {
		log.Print(err)
	}
	return err
}

func localRequests(next http.Handler, addr *net.TCPAddr) http.Handler {
	loopback := addr.IP.IsLoopback()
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
			if err != nil || u == nil || (u.Scheme != "http" && u.Scheme != "https") || !strings.EqualFold(u.Host, r.Host) {
				http.Error(w, "Invalid Origin", http.StatusForbidden)
				return
			}
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}
