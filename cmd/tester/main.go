// Command tester builds tus clients and servers, checks them and writes the results.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"implementation-tester/internal/compat"
)

func main() {
	home, _ := os.UserHomeDir()
	root := flag.String("root", ".", "directory with implementations/ and results/")
	repos := flag.String("repos", filepath.Join(home, "code"), "directory with the checkouts of the clients and servers, which are only read")
	flag.Parse()
	if flag.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "unexpected argument %q\n", flag.Arg(0))
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	err := compat.Run(ctx, *root, *repos)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}
