package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"cc-gateway/internal/textutil"
	"cc-gateway/internal/topology"
	"cc-gateway/internal/workerapi"
)

func workerCLI(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: cc-gateway worker <topology|submit>")
	}
	switch args[0] {
	case "topology":
		return workerTopology(ctx, args[1:], stdout)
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
		return errors.New("submission blocked; fix the findings and run worker submit again")
	}
	if !out.Submission.Submitted {
		fmt.Fprintf(stdout, "Verification policy approval required for tree_hash %s. Report this to the main agent.\n", out.Submission.TreeHash)
		return nil
	}
	fmt.Fprintf(stdout, "Submission accepted (verification: %s). Do not edit further or re-submit; finish now and return a concise summary.\n", out.Submission.VerifyStatus)
	return nil
}

func printSubmitFindings(stdout io.Writer, out workerapi.WorkerResponse) {
	for _, finding := range out.HardErrors {
		fmt.Fprintln(stdout, textutil.Clip(finding, 512))
	}
	for _, item := range out.BlockingDebt {
		fmt.Fprintf(stdout, "%s %s: %s\n", item.Kind, textutil.Clip(item.Path, 512), textutil.Clip(item.Message, 500))
	}
	for _, warning := range out.Warnings {
		fmt.Fprintf(stdout, "%s %s: %s\n", warning.Code, textutil.Clip(warning.Target, 512), textutil.Clip(warning.Message, 500))
		if detail := diagnosticTail(strings.Join(warning.Evidence, "\n")); detail != "" {
			fmt.Fprintln(stdout, detail)
		}
	}
	if out.FindingCount > len(out.HardErrors)+len(out.BlockingDebt)+len(out.Warnings) {
		fmt.Fprintln(stdout, "More findings are available in worker topology --mode coverage or in the dashboard.")
	}
}

func workerTopology(ctx context.Context, args []string, stdout io.Writer) error {
	var query topology.QueryOptions
	flags := flag.NewFlagSet("worker topology", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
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
	flags.StringVar(&query.Quadrant, "quadrant", "", "coverage filter: all, dead_unowned, dead_owned, unowned_active, or healthy")
	flags.IntVar(&query.Limit, "limit", 0, "page size (default 20, maximum 50)")
	flags.IntVar(&query.Offset, "offset", 0, "zero-based page offset")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		flags.SetOutput(stdout)
		flags.Usage()
		return err
	} else if err != nil {
		return errors.New("invalid worker topology flags (use --help)")
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected worker topology arguments")
	}
	options, err := query.Normalized()
	if err != nil {
		return err
	}
	if options.Mode == "schema" {
		return json.NewEncoder(stdout).Encode(topology.QuerySchema())
	}
	var result json.RawMessage
	if err := callWorker(ctx, "topology", query, &result); err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(result)
}

func diagnosticTail(detail string) string {
	const maxBytes, maxLines = 2400, 40
	detail = strings.TrimSpace(detail)
	lines := strings.Split(detail, "\n")
	if len(lines) <= maxLines && len(detail) <= maxBytes {
		return detail
	}
	detail = strings.Join(lines[max(0, len(lines)-(maxLines-1)):], "\n")
	const omitted = "...\n"
	start := max(0, len(detail)-maxBytes+len(omitted))
	for start < len(detail) && !utf8.RuneStart(detail[start]) {
		start++
	}
	return omitted + detail[start:]
}

func callWorker(ctx context.Context, operation string, in, out any) error {
	base, err := url.Parse(os.Getenv("CC_GATEWAY_URL"))
	id, token := os.Getenv("CC_GATEWAY_TASK_ID"), os.Getenv("CC_GATEWAY_WORKER_TOKEN")
	if err != nil || base.Scheme != "http" || !net.ParseIP(base.Hostname()).IsLoopback() || base.Port() == "" || base.User != nil ||
		len(id) != 16 || strings.Trim(id, "0123456789abcdef") != "" || token == "" {
		return errors.New("worker commands require an active gateway task with loopback credentials")
	}
	limit := 5 * time.Second
	if operation == "submit" {
		limit = 125 * time.Minute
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
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	d := json.NewDecoder(io.LimitReader(response.Body, 8<<20))
	if response.StatusCode != http.StatusOK {
		var failure workerapi.WorkerResponse
		status := fmt.Sprintf("%d %s", response.StatusCode, http.StatusText(response.StatusCode))
		if err := d.Decode(&failure); err == nil && failure.Error != "" {
			if operation == "topology" {
				failure.Error = strings.Map(func(char rune) rune {
					if unicode.IsControl(char) {
						return ' '
					}
					return char
				}, strings.ReplaceAll(failure.Error, token, "[redacted]"))
				failure.Error = textutil.Clip(failure.Error, 512)
			}
			return fmt.Errorf("worker API returned %s: %s", status, failure.Error)
		}
		return fmt.Errorf("worker API returned %s", status)
	}
	if err := d.Decode(out); err != nil {
		return fmt.Errorf("decode worker API response: %w", err)
	}
	return nil
}
