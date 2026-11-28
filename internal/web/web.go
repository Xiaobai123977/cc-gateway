package web

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"time"

	"cc-gateway/internal/manager"
)

//go:embed static
var static embed.FS

func Register(mux *http.ServeMux, tasks *manager.Manager, repos *RecentRepos) {
	assets, _ := fs.Sub(static, "static")
	files := http.FileServerFS(assets)
	for _, path := range []string{"GET /{$}", "GET /style.css", "GET /app.js", "GET /topology.css", "GET /topology.js", "GET /topology_canvas.js"} {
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
	registerTopology(mux, tasks, repos)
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
