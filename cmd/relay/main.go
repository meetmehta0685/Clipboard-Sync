// Command relay is the relay server. It passes encrypted messages between
// devices, keeps recent ones for devices that are offline, and serves the
// phone app.
package main

import (
	"flag"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/meetmehta0685/Clipboard-Sync/internal/hub"
)

func main() {
	addr := flag.String("addr", ":8787", "listen address")
	web := flag.String("web", "web/dist", "directory of the built phone app")
	history := flag.Int("history", 50, "messages to keep per room")
	roomMB := flag.Int("room-mb", 64, "MiB to keep per room")
	totalMB := flag.Int("total-mb", 512, "MiB to keep in total")
	cert := flag.String("tls-cert", "", "TLS certificate file, unless a proxy handles TLS")
	key := flag.String("tls-key", "", "TLS key file")
	flag.Parse()

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	limits := hub.Limits{RoomMessages: *history, RoomBytes: *roomMB << 20, TotalBytes: *totalMB << 20}
	mux := http.NewServeMux()
	mux.Handle("GET /ws", hub.New(limits, log))
	mux.HandleFunc("GET /healthz", func(http.ResponseWriter, *http.Request) {})
	app := http.FileServer(http.Dir(*web))
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache") // or phones keep an old app after an upgrade
		app.ServeHTTP(w, r)
	})
	srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}

	log.Info("relay listening", "addr", *addr)
	var err error
	if *cert != "" {
		err = srv.ListenAndServeTLS(*cert, *key)
	} else {
		err = srv.ListenAndServe()
	}
	log.Error("relay stopped", "err", err)
	os.Exit(1)
}
