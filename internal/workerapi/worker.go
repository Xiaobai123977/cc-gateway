package workerapi

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"

	"cc-gateway/internal/gate"
	"cc-gateway/internal/manager"
	"cc-gateway/internal/textutil"
	"cc-gateway/internal/topology"
)

type WorkerResponse struct {
	Error        string              `json:"error,omitempty"`
	Submission   *manager.Submission `json:"submission,omitempty"`
	VerifyStatus string              `json:"verify_status,omitempty"`
	HardErrors   []string            `json:"hard_errors,omitempty"`
	BlockingDebt []gate.DebtEntry    `json:"blocking_debt,omitempty"`
	Warnings     []gate.Warning      `json:"warnings,omitempty"`
	FindingCount int                 `json:"finding_count,omitempty"`
}

func Register(mux *http.ServeMux, tasks *manager.Manager) {
	for _, operation := range []string{"topology", "submit"} {
		mux.HandleFunc("POST /api/worker/{id}/"+operation, func(w http.ResponseWriter, r *http.Request) {
			host, _, _ := net.SplitHostPort(r.RemoteAddr)
			if !net.ParseIP(host).IsLoopback() || r.Header.Get("Origin") != "" {
				http.Error(w, "worker API requires a local CLI", http.StatusForbidden)
				return
			}
			token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			if !ok || token == "" {
				http.Error(w, "worker credentials required", http.StatusUnauthorized)
				return
			}
			d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10))
			d.DisallowUnknownFields()
			var query topology.QueryOptions
			var input any = &query
			if operation == "submit" {
				input = &struct{}{}
			}
			if err := d.Decode(input); err != nil || d.Decode(new(any)) != io.EOF {
				http.Error(w, "invalid worker request", http.StatusBadRequest)
				return
			}
			id := r.PathValue("id")
			var out WorkerResponse
			var body any = &out
			var err error
			if operation == "topology" {
				var result manager.TopologyQueryResult
				result, err = tasks.QueryWorkerTopology(r.Context(), id, token, query)
				if err == nil {
					body = &result
				}
			} else {
				var report gate.Report
				report, out.Submission, err = tasks.SubmitWorker(r.Context(), id, token)
				out.VerifyStatus = report.VerifyStatus
				out.FindingCount = len(report.HardErrors) + len(report.BlockingDebt) + len(report.Warnings)
				left := gate.WarningPreviewLimit
				out.HardErrors = report.HardErrors[:min(left, len(report.HardErrors))]
				left -= len(out.HardErrors)
				out.BlockingDebt = report.BlockingDebt[:min(left, len(report.BlockingDebt))]
				left -= len(out.BlockingDebt)
				out.Warnings = report.Warnings[:min(left, len(report.Warnings))]
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			if err != nil {
				out.Error = textutil.Clip(strings.ReplaceAll(err.Error(), token, "[redacted]"), 1024)
				if errors.Is(err, manager.ErrWorkerAccess) {
					w.WriteHeader(http.StatusForbidden)
				} else {
					w.WriteHeader(http.StatusBadRequest)
				}
			}
			_ = json.NewEncoder(w).Encode(body)
		})
	}
}
