package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"cc-gateway/internal/manager"
	"cc-gateway/internal/topology"
)

func registerTopology(mux *http.ServeMux, tasks *manager.Manager) {
	mux.HandleFunc("GET /api/topology", func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		mode := query.Get("mode")
		if mode == "" || mode == "overview" {
			view, err := tasks.TopologyOverview(r.Context(), query.Get("workdir"))
			if err != nil {
				writeTopologyError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeTopologyJSON(w, http.StatusOK, view)
			return
		}
		opts := topology.QueryOptions{
			Mode: mode, Workdir: query.Get("workdir"), NodeID: query.Get("node_id"),
			Kind: query.Get("kind"), Query: query.Get("q"), Path: query.Get("path"), Symbol: query.Get("symbol"),
			Quadrant: query.Get("quadrant"),
		}
		for _, option := range []struct {
			name   string
			target *int
		}{{"line", &opts.Line}, {"limit", &opts.Limit}, {"offset", &opts.Offset}, {"depth", &opts.Depth}} {
			value, err := queryInt(query, option.name, 0)
			if err != nil {
				writeTopologyError(w, http.StatusBadRequest, err.Error())
				return
			}
			*option.target = value
		}
		result, err := tasks.QueryTopology(r.Context(), opts)
		if err != nil {
			writeTopologyError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeTopologyJSON(w, http.StatusOK, result)
	})
}

func queryInt(query url.Values, name string, fallback int) (int, error) {
	value := query.Get(name)
	if value == "" {
		return fallback, nil
	}
	number, err := strconv.Atoi(value)
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer", name)
	}
	return number, nil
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
