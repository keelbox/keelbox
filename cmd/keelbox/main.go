// Command keelbox provisions an Ubuntu machine as a box for AI coding
// agents, from one YAML config.
package main

import (
	"fmt"
	"os"

	"github.com/keelbox/keelbox/internal/cli"
	"github.com/keelbox/keelbox/internal/provider/vm"
)

func main() {
	if ok, err := vm.QEMUHelper(os.Args[1:]); ok {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(cli.Main(os.Args[1:], os.Stdout, os.Stderr))
}
