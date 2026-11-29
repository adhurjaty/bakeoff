package main

import (
	"context"
	"embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

//go:embed web
var webFS embed.FS

// The sample contest is used when no contest folder has been set up.
//
//go:embed sample
var sampleFS embed.FS

// Configuration, from environment variables:
//
//	PORT         port to listen on (default 8080)
//	DATA_DIR     directory for state.json (default ./data)
//	HOST_PIN     secret for host controls; host routes are disabled if unset
//	CONTEST_DIR  folder with entries.json and photos (default $DATA_DIR/contest)
//
// Run with -check DIR to validate a contest folder and exit, or -demo to
// play a simulated contest and print each step.
func main() {
	check := flag.String("check", "", "validate the contest folder `DIR` and exit")
	demo := flag.Bool("demo", false, "play a simulated contest in $DATA_DIR (default ./data-demo), print each step and exit")
	voters := flag.Int("voters", 12, "number of simulated voters for -demo")
	seed := flag.Uint64("seed", 1, "random seed for -demo")
	flag.Parse()
	if *check != "" {
		os.Exit(checkContest(os.Stdout, *check))
	}
	if *demo {
		os.Exit(runDemo(os.Stdout, env("DATA_DIR", "data-demo"), max(*voters, 3), *seed))
	}

	addr := ":" + env("PORT", "8080")
	dataDir := env("DATA_DIR", "data")
	hostPin := os.Getenv("HOST_PIN")
	if hostPin == "" {
		log.Println("WARNING: HOST_PIN is not set, so host controls are disabled")
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		log.Fatalf("data dir: %v", err)
	}
	contestDir := env("CONTEST_DIR", filepath.Join(dataDir, "contest"))
	contest, photos, sample, err := openContest(contestDir)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("contest %q with %d entries", contest.Title, len(contest.Entries))
	store, err := OpenStore(filepath.Join(dataDir, "state.json"), contest)
	if err != nil {
		log.Fatalf("open store: %v", err)
	}
	store.Bakeoff().SetSample(sample)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv := &http.Server{
		Addr:              addr,
		Handler:           routes(NewServer(store, hostPin, photos, contestDir)),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		// No WriteTimeout: event streams stay open indefinitely.
		// Request contexts derive from ctx, so open streams end on shutdown.
		BaseContext: func(net.Listener) context.Context { return ctx },
	}

	storeDone := make(chan struct{})
	go func() {
		store.Run(ctx, 500*time.Millisecond)
		close(storeDone)
	}()

	go func() {
		log.Printf("listening on %s", addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()

	<-ctx.Done()
	log.Println("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("shutdown: %v", err)
	}
	<-storeDone
	if err := store.Flush(); err != nil {
		log.Printf("final save failed: %v", err)
	} else {
		log.Println("state saved")
	}
}

func routes(api *Server) http.Handler {
	static, err := fs.Sub(webFS, "web")
	if err != nil {
		panic(err)
	}
	files := http.FileServerFS(static)

	// Pages and API routes: every one of these gets a device cookie.
	app := http.NewServeMux()
	app.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		// Revalidate on every load, so phones never keep an old copy after a redeploy.
		w.Header().Set("Cache-Control", "no-cache")
		files.ServeHTTP(w, r)
	})
	app.HandleFunc("GET /host", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFileFS(w, r, static, "host.html")
	})
	api.Register(app)

	mux := http.NewServeMux()
	mux.Handle("/", withDevice(app))
	// The health check is outside withDevice, so probes don't get cookies.
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprintln(w, "ok")
	})
	return mux
}

// openContest loads the contest from dir. If dir has no entries.json, it
// falls back to the built-in sample contest, so a fresh deploy still runs.
// An entries.json that exists but has problems is an error: the host
// should fix it rather than run the wrong contest. The returned FS serves
// the photos.
func openContest(dir string) (c Contest, photos fs.FS, sample bool, err error) {
	fsys := os.DirFS(dir)
	if _, err := fs.Stat(fsys, entriesFile); errors.Is(err, fs.ErrNotExist) {
		log.Printf("WARNING: no %s in %s, so the sample contest is running", entriesFile, dir)
		sub, err := fs.Sub(sampleFS, "sample")
		if err != nil {
			return Contest{}, nil, false, err
		}
		c, err := LoadContest(sub)
		return c, sub, true, err
	}
	c, err = LoadContest(fsys)
	if err != nil {
		return Contest{}, nil, false, fmt.Errorf("contest folder %s: %w", dir, err)
	}
	return c, fsys, false, nil
}

// checkContest validates a contest folder for -check and returns the exit code.
func checkContest(w io.Writer, dir string) int {
	c, err := LoadContest(os.DirFS(dir))
	if err != nil {
		fmt.Fprintln(w, err)
		return 1
	}
	fmt.Fprintf(w, "%s: %q with %d entries\n", dir, c.Title, len(c.Entries))
	for _, e := range c.Entries {
		fmt.Fprintf(w, "  %-12s %s (%s), photo %s\n", e.ID, e.Name, e.Team, e.Photo)
	}
	return 0
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
