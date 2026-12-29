//go:build !windows

package main

import (
	"fmt"
	"log"
	"os"

	"easemyprints/printagent/internal/core"
	"easemyprints/printagent/internal/platform"
)

// Linux console mode — sirf development/test ke liye.
func main() {
	plat, err := platform.New()
	if err != nil {
		log.Fatal(err)
	}
	store, err := core.OpenStore(plat.DataDir)
	if err != nil {
		log.Fatal(err)
	}
	agent := core.NewAgent(store, plat, log.New(os.Stdout, "", log.LstdFlags))
	if len(os.Args) > 2 && os.Args[1] == "pair" {
		if err := agent.Pair(os.Args[2], ""); err != nil {
			log.Fatal(err)
		}
		fmt.Println("paired:", agent.Snapshot().ShopName)
		return
	}
	fmt.Println("EaseMyPrints Print Agent", core.Version, "(console test mode)")
	agent.Run()
}
