//go:build !unix

package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "graceful-shutdown-test needs Linux or macOS, because Windows has no SIGTERM. On Windows, run it in WSL.")
	os.Exit(2)
}
