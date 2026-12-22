// Package app is the brickstock web app: inventory, instructions, parts and
// orders on top of one SQLite database.
package app

import (
	"context"
	"errors"
	"flag"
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
)

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// Run reads the flags and serves the app until it is told to stop.
func Run() error {
	addr := flag.String("addr", env("BRICKSTOCK_ADDR", "127.0.0.1:8080"), "address to listen on")
	data := flag.String("data", env("BRICKSTOCK_DATA", "data"), "folder for the database and files")
	secure, err := strconv.ParseBool(env("BRICKSTOCK_HTTPS", "false"))
	if err != nil {
		return fmt.Errorf("BRICKSTOCK_HTTPS must be true or false: %w", err)
	}
	https := flag.Bool("https", secure, "the app is served over HTTPS by a proxy: send cookies over HTTPS only")
	health := flag.Bool("health", false, "check a running instance and exit")
	backup := flag.Bool("backup", false, "write a backup to standard output and exit")
	restoring := flag.Bool("restore", false, "read a backup from standard input into an empty data folder and exit")
	flag.Parse()

	if *health {
		return checkHealth(*addr)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *restoring {
		return restore(ctx, *data, os.Stdin)
	}
	if *backup && !hasDatabase(*data) {
		return fmt.Errorf("there is no database in %s", *data)
	}
	store, err := openStore(*data)
	if err != nil {
		return err
	}
	defer store.Close()

	if *backup {
		return store.Backup(ctx, *data, os.Stdout)
	}
	if err := cleanBackups(*data); err != nil {
		return err
	}

	catalog := newCatalog(store, *data)
	library := newLibrary(store, *data)
	if err := library.Clean(); err != nil {
		return err
	}
	srv, err := newServer(store, catalog, library, *data, *https)
	if err != nil {
		return err
	}
	if n, err := store.CountUsers(ctx); err != nil {
		return err
	} else if n == 0 {
		slog.Info("no accounts yet: open the app and enter this setup code", "code", srv.setupCode)
	}
	go catalog.Run(ctx)
	go library.Run(ctx)

	hs := &http.Server{
		Addr:              *addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       time.Minute,
		WriteTimeout:      2 * time.Minute, // see allowSlow
		IdleTimeout:       2 * time.Minute,
	}
	failed := make(chan error, 1)
	go func() { failed <- hs.ListenAndServe() }()
	slog.Info("listening", "addr", *addr)
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := hs.Shutdown(shutdown); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return nil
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
