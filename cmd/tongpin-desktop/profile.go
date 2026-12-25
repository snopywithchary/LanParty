package main

import (
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type launch struct {
	dir       string
	quit      bool
	shareHome string
}

func parseLaunch(args []string) (launch, error) {
	var opts launch
	flags := flag.NewFlagSet("Tongpin", flag.ContinueOnError)
	flags.StringVar(&opts.dir, "data", os.Getenv("TONGPIN_HOME"), "同频数据目录")
	flags.BoolVar(&opts.quit, "quit", false, "退出该目录下正在运行的同频")
	if err := flags.Parse(args); err != nil {
		return launch{}, err
	}
	if flags.NArg() != 0 {
		return launch{}, errors.New("不支持的位置参数")
	}
	if opts.dir == "" {
		opts.shareHome, _ = os.UserHomeDir()
		root, err := os.UserCacheDir()
		if err != nil {
			return launch{}, err
		}
		opts.dir = filepath.Join(root, "TongpinData")
	}
	dir, err := filepath.Abs(opts.dir)
	if err != nil {
		return launch{}, err
	}
	if !opts.quit {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return launch{}, err
		}
	}
	opts.dir, err = filepath.EvalSymlinks(dir)
	if opts.shareHome == "" {
		opts.shareHome = opts.dir
	}
	return opts, err
}

// Resolve aliases before deriving the mutex name. Never send a command to a
// different profile, even if both executables share a display name.
func (o launch) instanceID() string {
	return fmt.Sprintf("tongpin.%x", sha256.Sum256([]byte(strings.ToLower(o.dir))))
}
