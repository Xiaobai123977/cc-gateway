package web

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"

	"cc-gateway/internal/gate"
	"cc-gateway/internal/manager"
	"cc-gateway/internal/topology"
)

const WorkerWarningLimit = 20

type WorkerInput struct {
	File    string            `json:"file,omitempty"`
	Cwd     string            `json:"cwd,omitempty"`
	Warning string            `json:"warning,omitempty"`
	Reason  string            `json:"reason,omitempty"`
	Reasons map[string]string `json:"reasons,omitempty"`
}

type WorkerResponse struct {
	Error             string              `json:"error,omitempty"`
	OutsideScope      string              `json:"outside_scope,omitempty"`
	Submission        *manager.Submission `json:"submission,omitempty"`
	HardErrors        []string            `json:"hard_errors,omitempty"`
	Warnings          []gate.Warning      `json:"warnings,omitempty"`
	OpenWarningCount  int                 `json:"open_warning_count,omitempty"`
	WarningsTruncated bool                `json:"warnings_truncated,omitempty"`
}

func RegisterWorker(mux *http.ServeMux, tasks *manager.Manager) {
	mux.HandleFunc("POST /api/worker/{id}/{operation}", func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		if !net.ParseIP(host).IsLoopback() || r.Header.Get("Origin") != "" {
			http.Error(w, "worker API requires a local CLI", http.StatusForbidden)
			return
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			http.Error(w, "worker credentials required", http.StatusUnauthorized)
			return
		}
		var in WorkerInput
		var query topology.QueryOptions
		var input any = &in
		operation := r.PathValue("operation")
		d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10))
		if operation == "topology" {
			input = &query
			d.DisallowUnknownFields()
		}
		if err := d.Decode(input); err != nil || d.Decode(new(any)) != io.EOF {
			http.Error(w, "invalid worker request", http.StatusBadRequest)
			return
		}
		id, token := r.PathValue("id"), strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		var out WorkerResponse
		var body any = &out
		var err error
		switch operation {
		case "check":
			out.OutsideScope, err = tasks.CheckWorkerPath(id, token, in.Cwd, in.File)
		case "explain":
			err = tasks.ExplainWorker(id, token, in.File, in.Warning, in.Reason)
		case "topology":
			var result manager.TopologyQueryResult
			result, err = tasks.QueryWorkerTopology(r.Context(), id, token, query)
			if err == nil {
				body = &result
			}
		case "submit":
			var report gate.Report
			report, out.Submission, err = tasks.SubmitWorker(r.Context(), id, token, in.Reasons)
			for _, finding := range report.HardErrors {
				out.HardErrors = append(out.HardErrors, tasks.WorkerDiagnostic(finding))
			}
			preview := workerWarningPreview(report.Warnings)
			out.OpenWarningCount = report.OpenWarningCount
			out.WarningsTruncated = len(preview) < len(report.Warnings)
			for _, warning := range preview {
				warning.Message = tasks.WorkerDiagnostic(warning.Message)
				warning.Target = tasks.WorkerDiagnostic(warning.Target)
				evidence := warning.Evidence
				warning.Evidence = nil
				for i, item := range evidence {
					// Older verification receipts used a private log locator.
					if warning.Code != "verify_failed" || i != 1 || !strings.HasPrefix(item, "log_run=") {
						warning.Evidence = append(warning.Evidence, tasks.WorkerDiagnostic(item))
					}
				}
				out.Warnings = append(out.Warnings, warning)
			}
		default:
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if err != nil {
			out.Error = tasks.WorkerDiagnostic(err.Error())
			if errors.Is(err, manager.ErrWorkerAccess) {
				w.WriteHeader(http.StatusForbidden)
			} else {
				w.WriteHeader(http.StatusBadRequest)
			}
		}
		_ = json.NewEncoder(w).Encode(body)
	})
}

func workerWarningPreview(warnings []gate.Warning) []gate.Warning {
	if len(warnings) <= WorkerWarningLimit {
		return warnings
	}
	var groups [3][]gate.Warning
	for _, warning := range warnings {
		priority := 0
		if warning.Status == "handled" || warning.WorkerReason != "" {
			priority = 2
		} else if warning.Code == "topology_quality" {
			priority = 1
		}
		if len(groups[priority]) < WorkerWarningLimit {
			groups[priority] = append(groups[priority], warning)
		}
	}
	preview := make([]gate.Warning, 0, WorkerWarningLimit)
	for _, group := range groups {
		preview = append(preview, group[:min(len(group), WorkerWarningLimit-len(preview))]...)
	}
	return preview
}
