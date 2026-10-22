// Command schemagen writes hangar's JSON Schemas. It runs via `go generate`.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Kamalesh-Seervi/hangar-labs/internal/blueprint"
	"github.com/Kamalesh-Seervi/hangar-labs/internal/fsutil"
)

func main() {
	out := flag.String("out", "schema/v1alpha1/lab.json", "output file for the lab blueprint schema")
	flag.Parse()
	data, err := blueprint.JSONSchema()
	if err == nil {
		err = os.MkdirAll(filepath.Dir(*out), 0o750)
	}
	if err == nil {
		err = fsutil.WriteFileAtomic(*out, data, 0o644)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "schemagen:", err)
		os.Exit(1)
	}
}
