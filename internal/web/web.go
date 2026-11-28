package web

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"strconv"
	"time"

	"cc-gateway/internal/manager"
)

//go:embed static
var static embed.FS

func Register(mux *http.ServeMux, tasks *manager.Manager) {
	assets, _ := fs.Sub(static, "static")
	files := http.FileServerFS(assets)
	for _, path := range []string{"GET /{$}", "GET /style.css", "GET /app.js"} {
		mux.Handle(path, files)
	}
	mux.HandleFunc("GET /api/tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		data, err := tasks.Inspect(r.PathValue("id"), manager.EventLimit)
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		_ = json.NewEncoder(w).Encode(data)
	})
	mux.HandleFunc("GET /api/events", func(w http.ResponseWriter, r *http.Request) {
		stream(w, r, tasks)
	})
	mux.HandleFunc("GET /api/topology", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		query := r.URL.Query()
		depth := 2
		if value := query.Get("depth"); value != "" {
			n, err := strconv.Atoi(value)
			if err != nil || n < 1 || n > 8 {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]string{"error": "depth must be between 1 and 8"})
				return
			}
			depth = n
		}
		view, err := tasks.TopologyView(r.Context(), query.Get("workdir"), query.Get("node_id"), depth, true)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		_ = json.NewEncoder(w).Encode(view)
	})
}

func stream(w http.ResponseWriter, r *http.Request, tasks *manager.Manager) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	controller := http.NewResponseController(w)
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		changed := tasks.Changes()
		list := tasks.List("all")
		for i := range list {
			list[i].FinalResult = ""
		}
		data, err := json.Marshal(list)
		if err != nil {
			return
		}
		_ = controller.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if _, err := fmt.Fprintf(w, "event: tasks\ndata: %s\n\n", data); err != nil {
			return
		}
		if controller.Flush() != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			// Re-send the snapshot to keep the connection alive.
		case <-changed:
			// Coalesce bursts of token deltas for dashboard clients.
			timer := time.NewTimer(100 * time.Millisecond)
			select {
			case <-timer.C:
			case <-r.Context().Done():
				timer.Stop()
				return
			}
		}
	}
}
