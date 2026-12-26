package main

import (
	"encoding/json"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"time"
)

func main() {
	port := flag.String("port", "9001", "port to listen on")
	name := flag.String("name", "backend-1", "backend identifier")
	flag.Parse()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"status":  "ok",
			"backend": *name,
		})
	})

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if delayRaw := r.URL.Query().Get("delay"); delayRaw != "" {
			if d, err := time.ParseDuration(delayRaw); err == nil && d > 0 {
				timer := time.NewTimer(d)
				select {
				case <-timer.C:
				case <-r.Context().Done():
					timer.Stop()
					return
				}
			}
		}

		status := http.StatusOK
		if statusRaw := r.URL.Query().Get("status"); statusRaw != "" {
			if code, err := strconv.Atoi(statusRaw); err == nil && code >= 100 && code <= 599 {
				status = code
			}
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"backend":           *name,
			"method":            r.Method,
			"path":              r.URL.Path,
			"query":             r.URL.RawQuery,
			"x_forwarded_for":   r.Header.Get("X-Forwarded-For"),
			"x_forwarded_host":  r.Header.Get("X-Forwarded-Host"),
			"x_forwarded_proto": r.Header.Get("X-Forwarded-Proto"),
		})
	})

	addr := ":" + *port
	slog.Info("mock backend listening", "name", *name, "addr", addr)
	if err := http.ListenAndServe(addr, mux); err != nil {
		slog.Error("mock backend stopped", "err", err)
		os.Exit(1)
	}
}
