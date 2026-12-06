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

	"cc-gateway/internal/gate"
	"cc-gateway/internal/runner"
	"cc-gateway/internal/topology"
	"cc-gateway/internal/workerapi"
)

type workerHookError struct{ error }

func workerCLI(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: cc-gateway worker <explain|submit|topology|check-hook>")
	}
	operation := args[0]
	var in workerapi.WorkerInput
	switch operation {
	case "topology":
		return workerTopology(ctx, args[1:], stdout)
	case "check-hook":
		if len(args) != 1 {
			return workerHookError{errors.New("check-hook does not take arguments")}
		}
		var hook struct {
			Cwd       string `json:"cwd"`
			ToolInput struct {
				File     string `json:"file_path"`
				Notebook string `json:"notebook_path"`
			} `json:"tool_input"`
		}
		if err := json.NewDecoder(io.LimitReader(stdin, 16<<20)).Decode(&hook); err != nil {
			return workerHookError{fmt.Errorf("read Claude Code hook input: %w", err)}
		}
		in.File, in.Cwd = hook.ToolInput.File, hook.Cwd
		if in.File == "" {
			in.File = hook.ToolInput.Notebook
		}
		if in.File == "" {
			return nil
		}
		operation = "check"
	case "explain", "submit":
		flags := flag.NewFlagSet("worker "+operation, flag.ContinueOnError)
		if operation == "explain" {
			flags.StringVar(&in.File, "file", "", "path relative to the worktree")
			flags.StringVar(&in.Warning, "warning", "", "warning ID")
			flags.StringVar(&in.Reason, "reason", "", "reason for the change")
		} else {
			in.Reasons = make(map[string]string)
			flags.Func("reason", "warning ID and reason, separated by =", func(value string) error {
				id, reason, ok := strings.Cut(value, "=")
				if !ok || id == "" || strings.TrimSpace(reason) == "" || in.Reasons[id] != "" {
					return errors.New("expected a unique warning ID with a reason")
				}
				in.Reasons[id] = reason
				return nil
			})
		}
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 0 {
			return errors.New("unexpected worker arguments")
		}
	default:
		return fmt.Errorf("unknown worker command %q", operation)
	}
	var out workerapi.WorkerResponse
	err := callWorker(ctx, operation, in, &out)
	if operation == "check" {
		if err != nil {
			return workerHookError{err}
		}
		if out.OutsideScope != "" {
			return workerHookError{fmt.Errorf("File %q is outside this task's scope. Leave it unchanged or run worker explain --file %q --reason REASON before retrying", out.OutsideScope, out.OutsideScope)}
		}
		return nil
	}
	if err != nil {
		return err
	}
	if operation == "explain" {
		fmt.Fprintln(stdout, "Explanation recorded.")
		return nil
	}
	fmt.Fprintf(stdout, "open_warning_count: %d\n", out.OpenWarningCount)
	for _, finding := range out.HardErrors {
		fmt.Fprintln(stdout, finding)
	}
	shown, truncated := 0, out.WarningsTruncated
	for _, warning := range out.Warnings {
		if warning.Status == "handled" || warning.WorkerReason != "" {
			continue
		}
		if shown == gate.WarningPreviewLimit {
			truncated = true
			break
		}
		shown++
		fmt.Fprintf(stdout, "%s %s %s: %s\n", warning.ID, warning.Code, runner.Clip(warning.Target, 512), runner.Clip(warning.Message, 500))
		switch warning.Code {
		case "verify_failed":
			if len(warning.Evidence) > 1 {
				fmt.Fprintln(stdout, "  "+runner.Clip(warning.Evidence[1], 500))
			}
			if len(warning.Evidence) > 0 && warning.Evidence[0] != "" {
				fmt.Fprintln(stdout, diagnosticTail(warning.Evidence[0]))
			}
		case "verify_skipped":
			fmt.Fprintln(stdout, "  Run worker submit to execute the declared verification plan.")
		case "orphan_code":
			if len(warning.Evidence) > 1 {
				fmt.Fprintln(stdout, "  Exported symbols:", runner.Clip(strings.Join(warning.Evidence[1:], ", "), 2400))
			}
			fmt.Fprintln(stdout, "  Add the file to the owning node's code_anchors and list relevant exports in symbols in the root topology.")
		case "git_merge_conflict":
			fmt.Fprintln(stdout, "  Resolve the conflicting changes in this worktree before submitting again.")
			if detail := strings.TrimSpace(strings.Join(warning.Evidence, "\n")); detail != "" {
				fmt.Fprintln(stdout, diagnosticTail(detail))
			}
		default:
			if warning.Code == "topology_stale" {
				fmt.Fprintln(stdout, "  Update the affected node's code_anchors, constraints, or edges in the root topology to match the implementation.")
			}
			if warning.Code == "signature_drift" {
				fmt.Fprintln(stdout, "  Update the affected code_anchors symbols or constraints to reflect the exported contract.")
			}
			if warning.Code != "out_of_scope_edit" && len(warning.Evidence) > 0 {
				fmt.Fprintln(stdout, diagnosticTail(strings.Join(warning.Evidence, "\n")))
			}
			printWorkerExplain(stdout, warning.ID, warning.Target, warning.Code == "out_of_scope_edit" && len(warning.Target) <= 512)
		}
	}
	if truncated {
		fmt.Fprintln(stdout, "Warning preview truncated. Use worker topology --mode coverage with --limit and --offset to page coverage gaps. The dashboard has the full warning report.")
	}
	if out.Submission == nil || !out.Submission.Submitted {
		return errors.New("submission needs fixes or explanations; run worker submit again afterward")
	}
	fmt.Fprintf(stdout, "Submitted for final review. Verification: %s. Explanations: %d.\n", out.Submission.VerifyStatus, len(out.Submission.Reasons))
	return nil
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
	flags.IntVar(&query.Depth, "depth", 0, "view depth (default 1, maximum 3)")
	flags.StringVar(&query.Path, "path", "", "repository-relative path to look up")
	flags.IntVar(&query.Line, "line", 0, "1-based line number for a path lookup")
	flags.StringVar(&query.Symbol, "symbol", "", "symbol name to look up")
	flags.StringVar(&query.Query, "query", "", "keyword to search for")
	flags.StringVar(&query.Kind, "kind", "", "dependency kind filter in deps mode")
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

func printWorkerExplain(stdout io.Writer, id, target string, byFile bool) {
	bash, ps := runner.WorkerCommands()
	bashArg, psArg := "--warning "+id, "--warning "+id
	if byFile {
		bashArg = "--file '" + strings.ReplaceAll(target, "'", `'\''`) + "'"
		psArg = "--file '" + strings.ReplaceAll(target, "'", "''") + "'"
	}
	fmt.Fprintf(stdout, "  Bash: %s explain %s --reason \"...\"\n", bash, bashArg)
	fmt.Fprintf(stdout, "  PowerShell: %s explain %s --reason \"...\"\n", ps, psArg)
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
				failure.Error = runner.Clip(failure.Error, 512)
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
