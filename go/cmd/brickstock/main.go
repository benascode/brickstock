// Brickstock keeps an inventory of a family's brick sets.
package main

import (
	"fmt"
	"os"

	"brickstock/internal/app"
)

func main() {
	if err := app.Run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
