// Package version exposes the package version without starting a service or a window.
package version

import (
	"fmt"
	"os"
)

// Set with -X when packaging. The default matches the current source tree.
var Number = "2.0.3"

func Requested() bool {
	if len(os.Args) != 2 || os.Args[1] != "--version" {
		return false
	}
	fmt.Println(Number)
	return true
}
