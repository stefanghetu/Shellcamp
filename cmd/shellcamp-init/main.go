// shellcamp-init is PID 1 inside a native sandbox. shellcampd starts it, never by hand.
package main

import (
	"fmt"
	"os"

	"github.com/ursus161/shellcamp/internal/sandbox/native"
)

func main() {
	if err := native.Init(); err != nil {
		fmt.Fprintln(os.Stderr, "shellcamp-init:", err)
		os.Exit(1)
	}
}
