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
		depth, err := queryInt(query, "depth", 2)
		if err != nil || depth < 1 || depth > 8 {
			writeTopologyError(w, http.StatusBadRequest, "depth must be between 1 and 8")
			return
		}
		if query.Get("full") == "1" {
			depth = topology.MaxDepth
		}
		view, err := tasks.TopologyView(r.Context(), query.Get("workdir"), query.Get("node_id"), depth, true)
		if err != nil {
			writeTopologyError(w, http.StatusBadRequest, err.Error())
			return
		}
		if view.Valid != nil && *view.Valid {
			notes := readProbeNotes(view.RepoRoot)
			overlayProbeNotes(view.Nodes, notes)
			if view.Node != nil {
				if probe := notes[view.Node.ID]; probe.Valid() {
					view.Node.Probe = probe
				}
			}
		}
		writeTopologyJSON(w, http.StatusOK, view)
	})
	mux.HandleFunc("GET /api/topology/search", func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		opts := topology.QueryOptions{Mode: "lookup", Workdir: query.Get("workdir"), Query: query.Get("q"), Path: query.Get("path"), Symbol: query.Get("symbol")}
		for _, option := range []struct {
			name   string
			target *int
		}{{"line", &opts.Line}, {"limit", &opts.Limit}, {"offset", &opts.Offset}} {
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
	mux.HandleFunc("GET /api/topology/dependencies", func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		opts := topology.QueryOptions{
			Mode: "deps", Workdir: query.Get("workdir"), NodeID: query.Get("node_id"),
			Kind: query.Get("kind"), Query: query.Get("q"),
		}
		for _, option := range []struct {
			name   string
			target *int
		}{{"limit", &opts.Limit}, {"offset", &opts.Offset}} {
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

func readProbeNotes(repo string) map[string]*topology.ProbeSpec {
	return topology.LoadProbeDocument(repo).Nodes
}

func overlayProbeNotes(nodes []topology.ViewNode, notes map[string]*topology.ProbeSpec) {
	for i := range nodes {
		node := &nodes[i]
		if probe := notes[node.ID]; probe.Valid() {
			node.Probe = probe
		}
		overlayProbeNotes(node.Children, notes)
	}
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
