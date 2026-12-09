// Command logview serves a read-only analytics dashboard for the robo.db log
// database written by the Unitree robot dog.
//
// Usage:
//
//	go run ./cmd/logview -db assets/robo.db -addr :8080
//
// Flags:
//
//	-db       path to the SQLite file (default assets/robo.db)
//	-addr     listen address        (default :8080, env ADDR)
//	-levels   JSON override of the logs.level -> name mapping (env LEVELS)
//	-open     open the browser on start (best effort)
//	-ro       refuse to take a write lock on the database
package main

import (
	"context"
	"errors"
	"flag"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"adbc-project/logview/internal/httpapi"
	"adbc-project/logview/internal/store"
	"adbc-project/logview/web"
)

func main() {
	var (
		dbPath = flag.String("db", envOr("DB", "assets/robo.db"), "path to the robo.db SQLite file")
		addr   = flag.String("addr", envOr("ADDR", ":8080"), "listen address")
		levels = flag.String("levels", os.Getenv("LEVELS"), `JSON level mapping, e.g. {"0":"debug","1":"info","2":"warn","3":"error"}`)
		ro     = flag.Bool("ro", false, "open the database read-only (needs write access to the -wal/-shm siblings anyway)")
		open   = flag.Bool("open", false, "open the dashboard in the default browser")
	)
	flag.Parse()

	levelMap, err := store.ParseLevelMap(*levels)
	if err != nil {
		log.Fatalf("logview: %v", err)
	}

	st, err := store.Open(store.Options{Path: *dbPath, ReadOnly: *ro, Levels: levelMap})
	if err != nil {
		log.Fatalf("logview: %v", err)
	}
	defer st.Close()

	assets, err := fs.Sub(web.Static, "static")
	if err != nil {
		log.Fatalf("logview: embedded assets: %v", err)
	}

	api := httpapi.New(st, assets)
	srv := &http.Server{
		Addr:              *addr,
		Handler:           api.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			log.Printf("shutdown: %v", err)
		}
	}()

	url := dashboardURL(*addr)
	log.Printf("logview serving %s on %s", st.Path(), url)
	if *open {
		go browse(url)
	}
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("logview: %v", err)
	}
	log.Printf("logview stopped")
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

// browse is best effort; headless machines simply ignore the failure.
// dashboardURL turns a listen address (":8080", "127.0.0.1:8080", "[::]:8080")
// into something a browser can actually open.
func dashboardURL(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		host, port = "localhost", strings.TrimPrefix(addr, ":")
	}
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		host = "localhost"
	}
	return "http://" + net.JoinHostPort(host, port) + "/"
}

func browse(url string) {
	time.Sleep(300 * time.Millisecond)
	var cmd string
	var args []string
	switch runtime.GOOS {
	case "darwin":
		cmd, args = "open", []string{url}
	case "windows":
		cmd, args = "rundll32", []string{"url.dll,FileProtocolHandler", url}
	default:
		cmd, args = "xdg-open", []string{url}
	}
	if err := exec.Command(cmd, args...).Start(); err != nil {
		log.Printf("could not open browser (%v): visit %s manually", err, url)
	}
}
