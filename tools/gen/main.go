// Command gen compiles spec/fragments and catalog/operations.yaml into
// internal/catalog/operations.json and docs/risk-table.md.
//
// It fails, and writes nothing, when any endpoint is unclassified or any
// catalog rule is broken.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/fernando-789-mx/runcloud-cli/internal/catalogbuild"
)

func main() {
	root := flag.String("root", ".", "repository root")
	check := flag.Bool("check", false, "fail if the generated files are out of date instead of writing them")
	flag.Parse()
	if err := run(*root, *check); err != nil {
		fmt.Fprintln(os.Stderr, "gen:", err)
		os.Exit(1)
	}
}

func run(root string, check bool) error {
	srcData, err := os.ReadFile(filepath.Join(root, "catalog", "operations.yaml"))
	if err != nil {
		return err
	}
	src, err := catalogbuild.ParseSource(srcData)
	if err != nil {
		return err
	}
	files, err := filepath.Glob(filepath.Join(root, "spec", "fragments", "api-*.yaml"))
	if err != nil {
		return err
	}
	fragments := map[string][]byte{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		fragments[strings.TrimSuffix(filepath.Base(f), ".yaml")] = b
	}

	ops, errs := catalogbuild.Build(src, fragments)
	if len(errs) > 0 {
		for _, e := range errs {
			fmt.Fprintln(os.Stderr, " -", e)
		}
		return fmt.Errorf("%d catalog problem(s)", len(errs))
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	if err := enc.Encode(ops); err != nil {
		return err
	}
	outputs := map[string][]byte{
		filepath.Join(root, "internal", "catalog", "operations.json"): buf.Bytes(),
		filepath.Join(root, "docs", "risk-table.md"):                  []byte(catalogbuild.RiskTable(ops)),
	}
	for path, want := range outputs {
		if check {
			got, _ := os.ReadFile(path)
			if !bytes.Equal(got, want) {
				return fmt.Errorf("%s is out of date; run go generate ./...", path)
			}
			continue
		}
		if err := os.WriteFile(path, want, 0o644); err != nil {
			return err
		}
	}
	if !check {
		fmt.Printf("%d operations from %d fragments\n", len(ops), len(fragments))
	}
	return nil
}
