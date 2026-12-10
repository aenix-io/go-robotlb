// Command fakehcloud serves the in-memory Hetzner Cloud API of
// test/fakehcloud, with its control endpoints, for end-to-end tests.
package main

import (
	"context"
	"net"
)

func main() {}

// serve is a stub that exits with 0.
//
//nolint:revive // the stub keeps the parameter name its implementation uses
func serve(address string) int {
	return 0
}

// run is a stub that serves nothing.
//
//nolint:revive // the stub keeps the parameter names its implementation uses
func run(ctx context.Context, listener net.Listener) error {
	return nil
}
