// Package app is brickstock: a web process for the family and a worker that
// downloads catalog, pictures and instructions. They share a PostgreSQL
// database and a folder for files.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"brickstock/internal/update"
)

const usage = `usage: brickstock <command>

  web             serve the app
  worker          download catalog, pictures and instructions, wait for more
  worker -once    the same, but stop when there is nothing left to do
  migrate         create or update the tables, run it before a new release
  backup          write a backup to standard output
  restore         read a backup from standard input into an empty installation
  health          check the web process on this host
  update          update a machine that Ansible has set up, needs root

Settings are environment variables:

  DATABASE_URL       PostgreSQL, or use the standard variables like PGHOST
  BRICKSTOCK_DATA    folder for pictures and instructions (data)
  BRICKSTOCK_ADDR    address of the web process (127.0.0.1:8080)
  BRICKSTOCK_HTTPS   true behind an HTTPS proxy: secure cookies (false)

  OTEL_EXPORTER_OTLP_ENDPOINT   send traces, metrics and logs there (off)`

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// Run executes a command until it is done or told to stop.
func Run(args []string) error {
	command := strings.Join(args, " ")
	addr, data := env("BRICKSTOCK_ADDR", "127.0.0.1:8080"), env("BRICKSTOCK_DATA", "data")
	switch command {
	case "health":
		return checkHealth(addr)
	case "web", "worker", "worker -once", "migrate", "backup", "restore", "update":
	default:
		return errors.New(usage)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if command == "update" {
		return update.Run(ctx)
	}
	store, err := openStore(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		return err
	}
	defer store.Close()

	switch command {
	case "migrate":
		return store.Migrate(ctx)
	case "restore":
		return store.Restore(ctx, data, os.Stdin)
	}
	if err := store.checkVersion(ctx); err != nil {
		return err
	}
	if command == "backup" {
		return store.Backup(ctx, data, os.Stdout)
	}
	process, _, _ := strings.Cut(command, " ")
	flush, err := startTelemetry(ctx, "brickstock-"+process, store)
	if err != nil {
		return fmt.Errorf("telemetry: %w", err)
	}
	defer flush()
	catalog, library := newCatalog(store, data), newLibrary(store, data)
	if command == "web" {
		return serve(ctx, addr, store, catalog, library, data)
	}
	err = work(ctx, store, catalog, library, command == "worker -once")
	if ctx.Err() != nil {
		return nil // told to stop
	}
	return err
}

func serve(ctx context.Context, addr string, store *Store, catalog *Catalog, library *Library, data string) error {
	https, err := strconv.ParseBool(env("BRICKSTOCK_HTTPS", "false"))
	if err != nil {
		return fmt.Errorf("BRICKSTOCK_HTTPS must be true or false: %w", err)
	}
	srv, err := newServer(store, catalog, library, data, https)
	if err != nil {
		return err
	}
	if code, err := store.SetupCode(ctx); err != nil {
		return err
	} else if code != "" {
		localLog.Info("no accounts yet: open the app and enter this setup code", "code", code)
	}
	hs := &http.Server{
		Addr:              addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       time.Minute,
		WriteTimeout:      2 * time.Minute, // see allowSlow
		IdleTimeout:       2 * time.Minute,
	}
	failed := make(chan error, 1)
	go func() { failed <- hs.ListenAndServe() }()
	slog.Info("listening", "addr", addr)
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second)
	defer cancel()
	err = hs.Shutdown(shutdown)
	if errors.Is(err, context.DeadlineExceeded) {
		return hs.Close() // cut off long downloads
	}
	return err
}

// checkHealth is the container health check: the image has no curl.
func checkHealth(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	if host == "" || strings.Trim(host, "0.:") == "" {
		host = "127.0.0.1"
	}
	client := http.Client{Timeout: 3 * time.Second}
	res, err := client.Get("http://" + net.JoinHostPort(host, port) + "/healthz")
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("status %s", res.Status)
	}
	return nil
}
