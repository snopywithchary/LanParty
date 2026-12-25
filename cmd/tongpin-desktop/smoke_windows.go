//go:build desktop_smoke

package main

import (
	"log"
	"os"
	"path/filepath"
	"slices"
)

func init() {
	testCLI = os.Getenv("TONGPIN_TEST_CLI")
	i := slices.Index(os.Args, "--data")
	if i < 0 || i+1 >= len(os.Args) || !filepath.IsAbs(os.Args[i+1]) {
		log.Fatal("桌面联调版必须用 --data 指定临时目录")
	}
	browserArgs = []string{"--remote-debugging-address=127.0.0.1", "--remote-debugging-port=0"}
}
