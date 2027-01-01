package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"cc-gateway/internal/gate"
	"cc-gateway/internal/manager"
	"cc-gateway/internal/textutil"
	"cc-gateway/internal/topology"
	"cc-gateway/internal/workerapi"
	"cc-gateway/internal/worktree"
)

func workerCLI(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: cc-gateway worker <topology|submit>")
	}
	switch args[0] {
	case "topology":
		return topologyCLI(ctx, args[1:], stdout, false)
	case "submit":
		if len(args) != 1 {
			return errors.New("worker submit does not take arguments")
		}
	default:
		return fmt.Errorf("unknown worker command %q", args[0])
	}
	var out workerapi.WorkerResponse
	if err := callWorker(ctx, "submit", struct{}{}, &out); err != nil {
		return err
	}
	printSubmitFindings(stdout, out)
	if out.Submission == nil {
		return errors.New("submission blocked; fix the findings or add a non-empty pass rationale in .cc-topology/probe.json and run worker submit again")
	}
	fmt.Fprintf(stdout, "Submission accepted (checks: %d, passed_findings: %d). Do not edit further or re-submit; finish now and return a concise summary.\n",
		len(out.Submission.Checks), len(out.Submission.PassedFindings))
	return nil
}

func printSubmitFindings(stdout io.Writer, out workerapi.WorkerResponse) {
	for _, finding := range out.HardErrors {
		fmt.Fprintln(stdout, textutil.Clip(finding, 512))
	}
	for _, item := range out.Findings {
		fmt.Fprintf(stdout, "%s %s: %s\n", item.Kind, textutil.Clip(item.Path, 512), textutil.Clip(item.Message, 500))
	}
	for _, item := range out.PassedFindings {
		fmt.Fprintf(stdout, "passed %s %s: %s\n", item.Kind, textutil.Clip(item.Path, 512), textutil.Clip(item.PassNote, 500))
	}
	if out.FindingCount > len(out.HardErrors)+len(out.Findings) {
		fmt.Fprintln(stdout, "More findings are available in worker topology --mode coverage or in the dashboard.")
	}
}

const topologyHelp = `Usage: cc-gateway topology [flags]   (worker alias: cc-gateway worker topology)

When to use each mode:
  --mode shallow [--depth N]                              Architecture skeleton & stats (default)
  --mode node --node-id ID [--node-ids A,B] [--limit N]   Anchors, live line spans, edges, deps, probe
  --mode lookup --query Q | --symbol S | --path P [--line N]   Find owners (prefer over blind grep)
  --mode deps [--kind K] [--query Q]                      External runtimes, libs, CLIs, env vars
  --mode coverage [--limit N] [--offset N]                File-ownership gaps & probe passes
  --mode schema                                           Authoring schema for .cc-topology/ (offline)

Flags:
`

func topologyCLI(ctx context.Context, args []string, stdout io.Writer, allowWorkdir bool) error {
	var query topology.QueryOptions
	flags := flag.NewFlagSet("topology", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	if allowWorkdir {
		flags.StringVar(&query.Workdir, "workdir", "", "repository directory to query directly (defaults to current directory when outside a worker task)")
	}
	flags.StringVar(&query.Mode, "mode", "", "shallow (default), node, lookup, coverage, deps, or schema")
	flags.StringVar(&query.NodeID, "node", "", "node ID to inspect")
	flags.Func("node-id", "node ID to inspect (repeatable)", func(id string) error {
		query.NodeIDs = append(query.NodeIDs, id)
		return nil
	})
	flags.Func("node-ids", "comma-separated node IDs to inspect", func(ids string) error {
		for _, id := range strings.Split(ids, ",") {
			query.NodeIDs = append(query.NodeIDs, strings.TrimSpace(id))
		}
		return nil
	})
	flags.IntVar(&query.Depth, "depth", 0, "view depth (root shallow default 2, maximum 3)")
	flags.StringVar(&query.Path, "path", "", "repository-relative path to look up")
	flags.IntVar(&query.Line, "line", 0, "1-based line number for a path lookup")
	flags.StringVar(&query.Symbol, "symbol", "", "symbol name to look up")
	flags.StringVar(&query.Query, "query", "", "keyword to search for")
	flags.StringVar(&query.Kind, "kind", "", "dependency kind filter in deps mode")
	flags.IntVar(&query.Limit, "limit", 0, "page size (default 20)")
	flags.IntVar(&query.Offset, "offset", 0, "zero-based page offset")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(stdout, topologyHelp)
		flags.SetOutput(stdout)
		flags.PrintDefaults()
		return err
	} else if err != nil {
		return errors.New("invalid topology flags (use --help)")
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected topology arguments")
	}
	options, err := query.Normalized()
	if err != nil {
		return err
	}
	if options.Mode == "schema" {
		return json.NewEncoder(stdout).Encode(topology.QuerySchema())
	}
	if allowWorkdir && (query.Workdir != "" || os.Getenv("CC_GATEWAY_WORKER_TOKEN") == "") {
		workdir := query.Workdir
		if workdir == "" {
			workdir = "."
		}
		options.Workdir = ""
		res, err := queryLocalTopology(ctx, workdir, options)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(res)
	}
	var result json.RawMessage
	if err := callWorker(ctx, "topology", query, &result); err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(result)
}

func queryLocalTopology(ctx context.Context, workdir string, options topology.QueryOptions) (manager.TopologyQueryResult, error) {
	dir, err := filepath.Abs(workdir)
	if err != nil {
		return manager.TopologyQueryResult{}, err
	}
	var g worktree.Git
	isGit := false
	if root, err := g.CheckoutRoot(ctx, dir); err == nil {
		dir, isGit = root, true
	}
	tree, err := topology.Load(dir)
	if err != nil {
		return manager.TopologyQueryResult{}, err
	}
	if options.Mode == "coverage" {
		var files []string
		if isGit {
			files, err = g.TopologyFiles(ctx, dir)
		} else {
			files, err = walkLocalFiles(dir)
		}
		if err != nil {
			return manager.TopologyQueryResult{}, err
		}
		cov := gate.ScanCoverage(ctx, tree, topology.LoadProbeDocument(dir), files)
		page := &manager.CoveragePage{
			TotalFiles: cov.TotalFiles, OwnedFiles: cov.OwnedFiles, UnownedFiles: cov.UnownedFiles,
			Total: len(cov.Gaps), Gaps: []gate.Finding{}, Passed: cov.Passed,
			Limit: options.Limit, Offset: options.Offset,
		}
		first := min(options.Offset, page.Total)
		last := first + min(options.Limit, page.Total-first)
		page.Gaps = append(page.Gaps, cov.Gaps[first:last]...)
		if last < page.Total {
			page.NextOffset = last
		}
		uFirst := min(options.Offset, len(cov.Unowned))
		uLast := uFirst + min(options.Limit, len(cov.Unowned)-uFirst)
		if uLast > uFirst {
			page.Unowned = append(page.Unowned, cov.Unowned[uFirst:uLast]...)
		}
		return manager.TopologyQueryResult{QueryResult: topology.QueryResult{Mode: options.Mode}, Coverage: page}, nil
	}
	idx := topology.NewIndex(tree)
	var probes topology.ProbeDocument
	if options.Mode == "node" {
		probes = topology.LoadProbeDocument(dir)
	}
	res, err := idx.Query(options, nil, func(name string) (*topology.Source, error) {
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil {
			return nil, err
		}
		return topology.ParseSource(name, data), nil
	}, probes)
	return manager.TopologyQueryResult{QueryResult: res}, err
}

func walkLocalFiles(dir string) ([]string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	var files []string
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || name == "." {
			return err
		}
		if entry.IsDir() {
			if name == ".git" || strings.HasSuffix(name, "/.git") {
				return fs.SkipDir
			}
			return nil
		}
		files = append(files, name)
		return nil
	})
	return files, err
}

func callWorker(ctx context.Context, operation string, in, out any) error {
	base, err := url.Parse(os.Getenv("CC_GATEWAY_URL"))
	id, token := os.Getenv("CC_GATEWAY_TASK_ID"), os.Getenv("CC_GATEWAY_WORKER_TOKEN")
	isLoopback := func(u *url.URL) bool {
		host := u.Hostname()
		return strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()
	}
	if err != nil || base.Scheme != "http" || !isLoopback(base) || base.Port() == "" || base.User != nil ||
		len(id) != 16 || strings.Trim(id, "0123456789abcdef") != "" || token == "" {
		return errors.New("worker commands require an active gateway task with loopback credentials")
	}
	limit := 5 * time.Second
	if operation == "submit" {
		limit = 2 * time.Minute
	} else if operation == "topology" {
		limit = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	base.Path, base.RawPath, base.RawQuery, base.Fragment = "/api/worker/"+id+"/"+operation, "", "", ""
	data, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base.String(), bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	d := json.NewDecoder(response.Body)
	if response.StatusCode != http.StatusOK {
		var failure workerapi.WorkerResponse
		status := fmt.Sprintf("%d %s", response.StatusCode, http.StatusText(response.StatusCode))
		if err := d.Decode(&failure); err == nil && failure.Error != "" {
			return fmt.Errorf("worker API returned %s: %s", status, failure.Error)
		}
		return fmt.Errorf("worker API returned %s", status)
	}
	if err := d.Decode(out); err != nil {
		return fmt.Errorf("decode worker API response: %w", err)
	}
	return nil
}
