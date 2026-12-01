package web

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"

	"cc-gateway/internal/manager"
	"cc-gateway/internal/topology"
)

func registerTopology(mux *http.ServeMux, tasks *manager.Manager, repos *RecentRepos) {
	mux.HandleFunc("GET /api/topology", func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		depth := 2
		if value := query.Get("depth"); value != "" {
			n, err := strconv.Atoi(value)
			if err != nil || n < 1 || n > 8 {
				writeTopologyError(w, http.StatusBadRequest, "depth must be between 1 and 8")
				return
			}
			depth = n
		}
		if query.Get("full") == "1" {
			depth = topology.MaxDepth
		}
		view, err := tasks.TopologyView(r.Context(), query.Get("workdir"), query.Get("node_id"), depth, true)
		if err != nil {
			writeTopologyError(w, http.StatusBadRequest, err.Error())
			return
		}
		if query.Get("node_id") == "" && view.Valid != nil && *view.Valid {
			if err := repos.Remember(view.RepoRoot, view.RootName); err != nil {
				log.Printf("remember topology repository: %v", err)
				w.Header().Set("X-CC-Recent-Repos", "unavailable")
			}
		}
		writeTopologyJSON(w, http.StatusOK, view)
	})
	mux.HandleFunc("GET /api/topology/repos", func(w http.ResponseWriter, r *http.Request) {
		writeTopologyJSON(w, http.StatusOK, repos.List())
	})
	mux.HandleFunc("DELETE /api/topology/repos", func(w http.ResponseWriter, r *http.Request) {
		dir := r.URL.Query().Get("workdir")
		if dir == "" {
			var args struct {
				Workdir string `json:"workdir"`
			}
			decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
			var extra any
			if decoder.Decode(&args) != nil || !errors.Is(decoder.Decode(&extra), io.EOF) {
				writeTopologyError(w, http.StatusBadRequest, "expected a JSON object with workdir")
				return
			}
			dir = args.Workdir
		}
		if strings.TrimSpace(dir) == "" || strings.ContainsRune(dir, 0) {
			writeTopologyError(w, http.StatusBadRequest, "workdir is required")
			return
		}
		if err := repos.Forget(dir); err != nil {
			log.Printf("forget topology repository: %v", err)
			writeTopologyError(w, http.StatusInternalServerError, "could not update recent repositories")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
	})
}

func writeTopologyJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeTopologyError(w http.ResponseWriter, status int, message string) {
	writeTopologyJSON(w, status, map[string]string{"error": message})
}
