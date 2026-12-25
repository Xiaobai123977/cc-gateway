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
	for _, path := range []string{"/{$}", "/style.css", "/app.js"} {
		mux.Handle("GET "+path, files)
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
	mux.HandleFunc("GET /api/capabilities", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		caps, err := tasks.Capabilities(r.Context(), r.URL.Query().Get("workdir"))
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		_ = json.NewEncoder(w).Encode(caps)
	})
	mux.HandleFunc("GET /api/events", func(w http.ResponseWriter, r *http.Request) {
		stream(w, r, tasks)
	})
	mux.HandleFunc("GET /api/tasks/{id}/verify-log", func(w http.ResponseWriter, r *http.Request) {
		step, err := strconv.Atoi(r.URL.Query().Get("step"))
		if err != nil || step < 0 {
			http.Error(w, "step must be a nonnegative index", http.StatusBadRequest)
			return
		}
		log, err := tasks.OpenVerifyLog(r.PathValue("id"), r.URL.Query().Get("run"), step)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer log.Close()
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		http.ServeContent(w, r, "verification.log", time.Time{}, log)
	})
	registerTopology(mux, tasks)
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
		list := tasks.List()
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
