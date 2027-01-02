// Command sluice-window is the settings window. "sluice settings" starts it. It
// is a program of its own because Fyne needs cgo and the graphics libraries of a
// desktop, and sluice must also run without them.
package main

import (
	"log"

	"github.com/madrazaldi/sluice/internal/config"
	"github.com/madrazaldi/sluice/internal/gui"
	"github.com/madrazaldi/sluice/internal/ipc"
)

func main() {
	dir, err := config.DefaultDir()
	if err != nil {
		log.Fatal(err)
	}
	gui.Run(ipc.NewClient(config.Path(dir, ipc.SocketName)))
}
