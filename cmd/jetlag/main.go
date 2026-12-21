// Command jetlag shifts the clock that running processes see.
package main

import (
	"context"
	"os"

	"gitlab.techtailors.net/slopkit/jetlag/internal/cli"
)

func main() {
	os.Exit(cli.Main(context.Background(), os.Args[1:], cli.DefaultEnv()))
}
