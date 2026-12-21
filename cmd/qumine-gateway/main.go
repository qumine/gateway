// Command qumine-gateway provides read-only Minecraft routing diagnostics.
package main

import (
	"fmt"
	"os"

	"github.com/qumine/gateway/internal/explain"
)

var version = "dev"

func main() {
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "explain" {
		os.Exit(explain.Run("qumine-gateway explain", args[1:]))
	}
	if len(args) == 1 && args[0] == "--version" {
		fmt.Println(version)
		return
	}
	fmt.Fprintln(os.Stderr, "Usage: qumine-gateway explain HOST [flags] or qumine-gateway --version")
	if len(args) != 1 || (args[0] != "--help" && args[0] != "-h") {
		os.Exit(2)
	}
}
