package main

import (
	"os"

	"psbx/internal/cli"
)

func main() {
	os.Exit(cli.Run(os.Args[1:]))
}
