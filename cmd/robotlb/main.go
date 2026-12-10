package main

import (
	"fmt"
	"os"

	"github.com/aenix-io/go-robotlb/cmd/robotlb/cmd"
)

//nolint:gochecknoglobals // set by ldflags at build time
var (
	Version = "development"
	Gitsha  = "development"
)

func main() {
	err := cmd.NewRootCommand(Version, Gitsha, cmd.RunController(Version)).Execute()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %s\n", cmd.FormatError(err))
		os.Exit(1)
	}
}
