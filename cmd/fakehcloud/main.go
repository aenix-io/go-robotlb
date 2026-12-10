// Command fakehcloud serves the in-memory Hetzner Cloud API of
// test/fakehcloud, with its control endpoints, for end-to-end tests.
package main

import (
	"context"
	"flag"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/cockroachdb/errors"

	"github.com/aenix-io/go-robotlb/test/fakehcloud"
)

const (
	readHeaderTimeout = 10 * time.Second
	shutdownTimeout   = 10 * time.Second
)

func main() {
	listen := flag.String("listen", ":8080", "address to serve the fake API and its /_fake/ control endpoints on")

	flag.Parse()
	os.Exit(serve(*listen))
}

// serve runs the fake on address until SIGINT or SIGTERM and returns the
// exit code.
func serve(address string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", address)
	if err != nil {
		slog.Error("failed to listen", "address", address, "error", err)

		return 1
	}

	slog.Info("serving the fake Hetzner Cloud API", "address", listener.Addr().String())

	err = run(ctx, listener)
	if err != nil {
		slog.Error("fakehcloud stopped", "error", err)

		return 1
	}

	return 0
}

// run serves a new fake on listener until ctx ends, then shuts down.
func run(ctx context.Context, listener net.Listener) error {
	server := &http.Server{
		Handler:           fakehcloud.New().Handler(),
		ReadHeaderTimeout: readHeaderTimeout,
	}

	served := make(chan error, 1)

	go func() { served <- server.Serve(listener) }()

	select {
	case err := <-served:
		return errors.Wrap(err, "failed to serve")
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()

	return errors.Wrap(server.Shutdown(shutdownCtx), "failed to shut down")
}
