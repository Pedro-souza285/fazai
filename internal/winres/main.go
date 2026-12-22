// winres writes the Windows resources of fazai.exe (icon, version and manifest) as a .syso object,
// which go build links into the package it lies in. scripts/windows/build.ps1 runs it; a plain
// go build makes the same program without them.
//
//	go run ./internal/winres -version v1.2.3 -dir cmd/fazai
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

func main() {
	version := flag.String("version", "dev", "version, as git describe prints it")
	dir := flag.String("dir", "", "package folder to write the object to")
	flag.Parse()
	if err := run(*version, *dir); err != nil {
		fmt.Fprintln(os.Stderr, "winres:", err)
		os.Exit(1)
	}
}

// run writes the object for the architecture this program was built for: go run builds it with
// the same GOARCH as the go build that follows. The file name keeps it out of other builds.
func run(version, dir string) error {
	if dir == "" {
		return fmt.Errorf("-dir must name a folder")
	}
	res, err := resources(version)
	if err != nil {
		return err
	}
	obj, err := object(runtime.GOARCH, res)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "rsrc_windows_"+runtime.GOARCH+".syso"), obj, 0o644)
}
