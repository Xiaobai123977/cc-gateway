package gate

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"cc-gateway/internal/runner"
	"cc-gateway/internal/subprocess"
	"cc-gateway/internal/topology"
)

func PlanHash(plan []topology.VerifyStep) string {
	data, _ := json.Marshal(plan)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func VerificationEnvironment() string {
	env := os.Environ()
	slices.Sort(env)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(env, "\x00"))))
}

func ExecutionKey(step topology.VerifyStep, environment string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(step.CommandKey()+"\x00"+environment)))
}

func (r *Report) SetStaticChecks() {
	if len(r.StaticChecks) == 0 {
		r.StaticChecks = []Check{
			{Name: "file_scope"}, {Name: "topology_schema"}, {Name: "code_anchors"}, {Name: "exported_signatures"},
		}
	}
	for i := range r.StaticChecks {
		r.StaticChecks[i].Status = "passed"
	}
	if len(r.HardErrors) > 0 && len(r.TopologyErrors) == 0 {
		r.StaticChecks[0].Status = "failed"
	} else if len(r.OutOfBounds) != 0 {
		r.StaticChecks[0].Status = "warning"
	}
	if len(r.TopologyErrors) != 0 {
		r.StaticChecks[1].Status = "warning"
		if len(r.HardErrors) != 0 {
			r.StaticChecks[1].Status = "failed"
		}
	}
	if len(r.AnchorErrors) != 0 || r.coverageGaps {
		r.StaticChecks[2].Status = "warning"
	}
	if len(r.Advisories) != 0 {
		r.StaticChecks[3].Status = "warning"
	}
	if r.StaticChecks[2].DurationMS == nil {
		r.StaticChecks[2].Status = "skipped"
	}
	if r.StaticChecks[3].DurationMS == nil {
		r.StaticChecks[3].Status = "skipped"
	}
}

func (r Report) Matches(tree, plan string) bool {
	return tree != "" && r.TreeHash == tree && r.PlanHash == plan
}

// RunVerification completes the dynamic stage and publishes immutable
// progress snapshots. Hard errors prevent commands from starting.
func RunVerification(ctx context.Context, report Report, plan []topology.VerifyStep, root, logRoot string, prior *Report, force, skip bool, publish func(Report)) (Report, error) {
	report.PlanHash, report.CheckedAt = PlanHash(plan), time.Now().UTC()
	report.VerifyEnv = VerificationEnvironment()
	report.VerifyStatus = "skipped"
	report.VerifySteps = make([]StepResult, len(plan))
	for i, step := range plan {
		report.VerifySteps[i] = StepResult{Name: step.Name, Status: "skipped"}
	}
	report.VerifySkipped = skip
	if len(report.HardErrors) > 0 || skip || len(plan) == 0 {
		return report, nil
	}
	if !force && prior != nil && prior.VerifyStatus == "passed" && prior.Matches(report.TreeHash, report.PlanHash) &&
		(prior.VerifyEnv == "" || prior.VerifyEnv == report.VerifyEnv) {
		report.VerifyStatus, report.Cached, report.CheckedAt = "passed", true, prior.CheckedAt
		report.VerifySteps, report.LogRun = slices.Clone(prior.VerifySteps), prior.LogRun
		return report, nil
	}
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return report, err
	}
	report.LogRun = hex.EncodeToString(nonce[:])
	dir := filepath.Join(logRoot, report.LogRun)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return report, fmt.Errorf("create verification log directory: %w", err)
	}
	report.VerifyStatus = "running"
	for i := range report.VerifySteps {
		report.VerifySteps[i].Status = "pending"
	}
	progress := func() {
		view := report
		view.VerifySteps = slices.Clone(report.VerifySteps)
		publish(view)
	}
	for i, step := range plan {
		report.VerifySteps[i].Status = "running"
		progress()
		result, err := executeStep(ctx, step, root, LogPath(dir, i))
		report.VerifySteps[i] = result
		if err != nil || result.Status != "passed" && step.IsRequired() {
			report.Passed, report.VerifyStatus = false, "failed"
			for j := i + 1; j < len(plan); j++ {
				report.VerifySteps[j].Status = "skipped"
			}
			report.CheckedAt = time.Now().UTC()
			return report, err
		}
		progress()
	}
	report.VerifyStatus, report.CheckedAt = "passed", time.Now().UTC()
	return report, nil
}

// UpdateVerificationWarnings retains failures on the same tree until the
// matching step runs again. A different verification plan may omit that step.
func (r *Report) UpdateVerificationWarnings(prior *Report, plan []topology.VerifyStep) {
	if r.VerifySkipped && len(r.VerifySteps) > 0 && len(r.HardErrors) == 0 {
		r.Warn("verify_skipped", "high", "verification", "The declared verification plan was explicitly skipped.")
	}
	ran := make(map[string]bool)
	for i, step := range r.VerifySteps {
		switch step.Status {
		case "passed", "failed", "warning":
			target := step.Name + "@" + PlanHash(plan[i : i+1])[:16]
			ran[target] = true
			if prior != nil && prior.PlanHash == r.PlanHash {
				// Earlier reports used the step name as the target.
				ran[step.Name] = true
			}
			if step.Status != "passed" {
				command := plan[i].Command
				if len(plan[i].Argv) > 0 {
					argv, _ := json.Marshal(plan[i].Argv)
					command = string(argv)
				}
				r.Warn("verify_failed", "high", target, fmt.Sprintf("Verification step %q failed.", step.Name),
					step.FailureDigest, "Command: "+runner.Clip(command, 800))
			}
		}
	}
	if prior != nil && r.TreeHash != "" && prior.TreeHash == r.TreeHash {
		for _, warning := range prior.Warnings {
			if warning.Code == "verify_failed" && !ran[warning.Target] {
				r.Warnings = append(r.Warnings, warning)
			}
		}
	}
}

func (r *Report) CopyVerificationWarnings(prior *Report) {
	if prior == nil || r.TreeHash == "" || r.TreeHash != prior.TreeHash {
		return
	}
	for _, warning := range prior.Warnings {
		if warning.Code == "verify_failed" || warning.Code == "verify_skipped" {
			r.Warnings = append(r.Warnings, warning)
		}
	}
}

func LogPath(dir string, step int) string { return filepath.Join(dir, fmt.Sprintf("%d.log", step)) }

func executeStep(ctx context.Context, step topology.VerifyStep, root, logPath string) (StepResult, error) {
	result := StepResult{Name: step.Name, Status: "passed"}
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		result.Status = "failed"
		return result, fmt.Errorf("open verification log: %w", err)
	}
	defer log.Close()
	start := time.Now()
	dir, err := stepDirectory(root, step.WorkdirRel)
	if err == nil {
		var cmd *exec.Cmd
		if len(step.Argv) != 0 {
			cmd = exec.Command(step.Argv[0], step.Argv[1:]...)
		} else {
			cmd = subprocess.Shell(step.Command)
		}
		cmd.Dir, cmd.Stdout, cmd.Stderr = dir, log, log
		deadline, cancel := context.WithTimeout(ctx, time.Duration(step.Timeout())*time.Second)
		err = subprocess.RunTree(deadline, cmd)
		cancel()
	}
	duration := time.Since(start).Milliseconds()
	result.DurationMS = &duration
	if err == nil {
		return result, nil
	}
	result.Status = "failed"
	if !step.IsRequired() && ctx.Err() == nil {
		result.Status = "warning"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		err = fmt.Errorf("verification timed out after %d seconds", step.Timeout())
	}
	var exit *exec.ExitError
	code := -1
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	}
	result.ExitCode = &code
	_, _ = fmt.Fprintln(log, "\n"+err.Error())
	result.FailureDigest = failureDigest(log)
	return result, ctx.Err()
}

func stepDirectory(root, rel string) (string, error) {
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	dir, err := filepath.EvalSymlinks(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return "", err
	}
	inside, err := filepath.Rel(root, dir)
	if err != nil || inside == ".." || strings.HasPrefix(inside, ".."+string(os.PathSeparator)) {
		return "", errors.New("verification workdir resolves outside the workspace")
	}
	info, err := os.Stat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("verification workdir is not a directory")
	}
	return dir, nil
}

func failureDigest(log *os.File) string {
	const scanBytes, maxBytes, maxLines = 32 << 10, 4096, 40
	size, err := log.Seek(0, io.SeekEnd)
	if err != nil {
		return ""
	}
	_, _ = log.Seek(max(0, size-scanBytes), io.SeekStart)
	data, _ := io.ReadAll(io.LimitReader(log, scanBytes))
	lines := strings.Split(strings.TrimSpace(strings.ToValidUTF8(string(data), "?")), "\n")
	selected := make([]bool, len(lines))
	for left, passes := maxBytes, 0; passes < 2; passes++ {
		used := 0
		for i := len(lines) - 1; i >= 0 && used < maxLines && left > 0; i-- {
			if selected[i] {
				used++
				continue
			}
			if passes == 0 {
				upper := strings.ToUpper(lines[i])
				if !strings.Contains(upper, "FAIL") && !strings.Contains(upper, "ERROR") && !strings.Contains(upper, "PANIC") && i != len(lines)-1 {
					continue
				}
			}
			lines[i] = runner.Clip(strings.TrimSuffix(lines[i], "\r"), min(800, left))
			selected[i] = true
			left -= len(lines[i]) + 1
			used++
		}
	}
	var out []string
	for i, line := range lines {
		if selected[i] {
			out = append(out, line)
		}
	}
	return runner.Clip(strings.Join(out, "\n"), maxBytes)
}
