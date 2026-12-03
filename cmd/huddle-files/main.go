// Command huddle-files serves read access to the shared project files
// export over a narrow, bearer-authenticated HTTP API.
//
// Environment:
//
//	HUDDLE_FILES_TOKEN      required, at least 32 bytes after trimming whitespace; otherwise refuse to start
//	HUDDLE_FILES_ROOT       export root holding project-<id>-files (default /data)
//	HUDDLE_FILES_ADDR       listen address (default :8081)
//	HUDDLE_FILES_LOG_LEVEL  debug, info, warn, error (default info)
//	HUDDLE_FILES_MAX_LIST   entries per list response (default 5000)
//	HUDDLE_FILES_MAX_UPLOAD_TIME  total time one upload may take (default 430s)
//	HUDDLE_FILES_MAX_INFLIGHT  concurrent file operations before 503 (default 64)
//	HUDDLE_FILES_MAX_ZIP_BYTES    summed file size one zip may hold (default 536870912, 512 MiB)
//	HUDDLE_FILES_MAX_ZIP_ENTRIES  files plus directories one zip may hold (default 10000)
//	HUDDLE_FILES_MAX_CONCURRENT_ZIPS  zip streams at once, apart from the shared limit (default 4)
//	HUDDLE_FILES_MAX_ZIP_TIME     total time one zip stream may take (default 15m)
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/andrewmyhre/huddle/files/broker"
)

type config struct {
	Token       string
	Root        string
	Addr        string
	LogLevel    slog.Level
	MaxEntries  int
	MaxInFlight int
	// MaxUploadDuration caps one upload's total time.
	MaxUploadDuration time.Duration
	// The zip caps (IMM-2428).
	MaxZipBytes, MaxZipEntries int64
	MaxZipDuration             time.Duration
	MaxConcurrentZips          int
}

func loadConfig(get func(string) string) (config, error) {
	c := config{Token: get("HUDDLE_FILES_TOKEN"), Root: get("HUDDLE_FILES_ROOT"), Addr: get("HUDDLE_FILES_ADDR"), MaxEntries: broker.DefaultMaxEntries, MaxInFlight: broker.DefaultMaxInFlight, MaxUploadDuration: broker.DefaultMaxUploadDuration, MaxZipBytes: broker.DefaultMaxZipBytes, MaxZipEntries: broker.DefaultMaxZipEntries, MaxZipDuration: broker.DefaultMaxZipDuration, MaxConcurrentZips: broker.DefaultMaxConcurrentZips}
	tok, err := broker.CheckToken(c.Token)
	if err != nil {
		return c, fmt.Errorf("HUDDLE_FILES_TOKEN: %w", err)
	}
	c.Token = tok
	if c.Root == "" {
		c.Root = "/data"
	}
	if c.Addr == "" {
		c.Addr = ":8081"
	}
	if v := get("HUDDLE_FILES_LOG_LEVEL"); v != "" {
		if err := c.LogLevel.UnmarshalText([]byte(v)); err != nil {
			return c, fmt.Errorf("HUDDLE_FILES_LOG_LEVEL: %w", err)
		}
	}
	if v := get("HUDDLE_FILES_MAX_LIST"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return c, errors.New("HUDDLE_FILES_MAX_LIST must be a positive integer")
		}
		c.MaxEntries = n
	}
	if v := get("HUDDLE_FILES_MAX_INFLIGHT"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return c, errors.New("HUDDLE_FILES_MAX_INFLIGHT must be a positive integer")
		}
		c.MaxInFlight = n
	}
	if v := get("HUDDLE_FILES_MAX_UPLOAD_TIME"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < time.Second {
			return c, errors.New("HUDDLE_FILES_MAX_UPLOAD_TIME must be a duration of at least 1s, e.g. 430s")
		}
		c.MaxUploadDuration = d
	}
	for _, z := range []struct {
		env string
		dst *int64
	}{{"HUDDLE_FILES_MAX_ZIP_BYTES", &c.MaxZipBytes}, {"HUDDLE_FILES_MAX_ZIP_ENTRIES", &c.MaxZipEntries}} {
		if v := get(z.env); v != "" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n < 1 {
				return c, errors.New(z.env + " must be a positive integer")
			}
			*z.dst = n
		}
	}
	if v := get("HUDDLE_FILES_MAX_CONCURRENT_ZIPS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return c, errors.New("HUDDLE_FILES_MAX_CONCURRENT_ZIPS must be a positive integer")
		}
		c.MaxConcurrentZips = n
	}
	if v := get("HUDDLE_FILES_MAX_ZIP_TIME"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < time.Second {
			return c, errors.New("HUDDLE_FILES_MAX_ZIP_TIME must be a duration of at least 1s, e.g. 15m")
		}
		c.MaxZipDuration = d
	}
	return c, nil
}

// newHTTPServer is the listener config: timeouts and header cap so an idle
// or slow client cannot pin a connection.
func newHTTPServer(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr: addr, Handler: h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
}

func main() {
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		fmt.Fprintln(os.Stderr, "huddle-files:", err)
		os.Exit(1)
	}
	log := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: cfg.LogLevel})).With("service", "huddle-files")
	if err := run(cfg, log); err != nil {
		log.Error("exiting", "err", err)
		os.Exit(1)
	}
}

// build wires the store, the broker and the listener from the config.
func build(cfg config, log *slog.Logger) (*http.Server, *broker.Server, func(), error) {
	store, err := broker.OpenStore(cfg.Root)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("open root: %w", err)
	}
	store.MaxEntries = cfg.MaxEntries
	store.MaxZipBytes, store.MaxZipEntries = cfg.MaxZipBytes, cfg.MaxZipEntries
	srv, err := broker.NewServer(store, cfg.Token, log)
	if err != nil {
		store.Close()
		return nil, nil, nil, err
	}
	srv.MaxInFlight = cfg.MaxInFlight
	srv.MaxZipDuration = cfg.MaxZipDuration
	srv.MaxConcurrentZips = cfg.MaxConcurrentZips
	if cfg.MaxUploadDuration > 0 {
		srv.MaxUploadDuration = cfg.MaxUploadDuration
	}
	return newHTTPServer(cfg.Addr, srv.Handler()), srv, func() { store.Close() }, nil
}

// sweepInterval is how often stale upload temp files are removed.
const sweepInterval = time.Hour

// sweepLoop removes stale upload temp files at start and then every
// interval, until ctx ends.
func sweepLoop(ctx context.Context, store *broker.Store, every time.Duration, log *slog.Logger) {
	for {
		n, err := store.SweepTemp(ctx, broker.TempMaxAge)
		if errors.Is(err, broker.ErrSweepBudget) {
			log.Warn("temp sweep ran out of time; it continues next run", "removed", n)
		} else if err != nil && ctx.Err() == nil {
			log.Error("temp sweep failed", "err", err)
		} else if n > 0 {
			log.Info("removed stale upload temp files", "count", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

func run(cfg config, log *slog.Logger) error {
	hs, srv, closeStore, err := build(cfg, log)
	if err != nil {
		return err
	}
	defer closeStore()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		sctx, c := context.WithTimeout(context.Background(), 10*time.Second)
		defer c()
		hs.Shutdown(sctx)
	}()
	go sweepLoop(ctx, srv.Store(), sweepInterval, log)
	log.Info("listening", "addr", cfg.Addr, "root", cfg.Root)
	if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
