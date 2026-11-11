// Command dirhelper is the dir mount helper alone, without the rest of
// stillsuit. The macOS binary embeds a Linux build of it and runs it in the
// podman machine, see internal/dirmount.
package main

import (
	"os"

	"stillsuit/internal/dirmount"
)

func main() {
	os.Exit(dirmount.HelperMain(os.Stdin, os.Stdout))
}
