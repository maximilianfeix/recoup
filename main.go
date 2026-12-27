// Command recoup finds every version of a file that still exists somewhere on
// this machine and brings back the one you want.
package main

import (
	"os"

	"github.com/maximilianfeix/recoup/internal/cli"
)

func main() {
	os.Exit(cli.Main(os.Args[1:], os.Stdout, os.Stderr))
}
