// Brickstock keeps an inventory of a family's brick sets.
package main

import (
	"log/slog"
	"os"

	"brickstock/internal/app"
)

func main() {
	if err := app.Run(); err != nil {
		slog.Error("brickstock stopped", "error", err)
		os.Exit(1)
	}
}
