package main

import (
	"fmt"
	"os"

	"github.com/fatedier/frp/internal/knockconfig"
)

func main() {
	sealed, err := knockconfig.Seal([]byte(os.Getenv("FRPS_CONFIG")), os.Getenv("KNOCK_CONFIG_KEY"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println(sealed)
}
