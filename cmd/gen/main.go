package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Defaults resolve relative to the repo root (where `make gen` runs).
const (
	defaultIn  = "endpoints.yaml"
	defaultOut = "config/settings/endpoints.json"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// specList is the repeatable -spec flag.
type specList []string

func (s *specList) String() string     { return strings.Join(*s, ",") }
func (s *specList) Set(v string) error { *s = append(*s, v); return nil }

// options is the parsed command line.
type options struct {
	products string
	specs    specList
	specDir  string
	check    bool
	out      string
}

// run is main without the process exit, so tests drive the real CLI. With no
// -spec and no -spec-dir the positional form `gen [in] [out]` behaves as it
// always has; with them, the only positional argument is the output file.
func run(args []string, stdout, stderr io.Writer) int {
	opts, err := parseArgs(args, stderr)
	if err != nil {
		return 2
	}
	specs, err := readSpecs(opts)
	if err != nil {
		fmt.Fprintln(stderr, "read:", err)
		return 1
	}
	j, err := GenerateSpecs(specs, splitProducts(opts.products))
	if err != nil {
		fmt.Fprintln(stderr, "generate:\n"+err.Error())
		return 1
	}
	return emit(opts, j, stdout, stderr)
}

func parseArgs(args []string, stderr io.Writer) (options, error) {
	var o options
	fs := flag.NewFlagSet("gen", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&o.products, "products", "", "comma-separated product names to load; empty loads all")
	fs.Var(&o.specs, "spec", "route spec file to merge (repeatable)")
	fs.StringVar(&o.specDir, "spec-dir", "", "directory whose *.yaml specs are merged, in name order, after -spec")
	fs.BoolVar(&o.check, "check", false, "validate and merge, write nothing")
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	o.out = defaultOut
	rest := fs.Args()
	if len(o.specs) == 0 && o.specDir == "" {
		o.specs = specList{defaultIn}
		if len(rest) > 0 {
			o.specs, rest = specList{rest[0]}, rest[1:]
		}
	}
	if len(rest) > 0 {
		o.out = rest[0]
	}
	return o, nil
}

// readSpecs loads -spec files in order, then the -spec-dir files sorted by name.
func readSpecs(o options) ([]NamedSpec, error) {
	paths := append([]string(nil), o.specs...)
	if o.specDir != "" {
		matches, err := filepath.Glob(filepath.Join(o.specDir, "*.yaml"))
		if err != nil {
			return nil, err
		}
		sort.Strings(matches)
		paths = append(paths, matches...)
	}
	specs := make([]NamedSpec, 0, len(paths))
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		specs = append(specs, NamedSpec{Name: filepath.Base(p), Raw: raw})
	}
	return specs, nil
}

func emit(o options, j []byte, stdout, stderr io.Writer) int {
	if o.check {
		fmt.Fprintf(stdout, "ok (%d endpoints, nothing written)\n", countEndpoints(j))
		return 0
	}
	if err := os.WriteFile(o.out, append(j, '\n'), 0o644); err != nil {
		fmt.Fprintln(stderr, "write:", err)
		return 1
	}
	fmt.Fprintf(stdout, "wrote %s (%d endpoints)\n", o.out, countEndpoints(j))
	return 0
}

// splitProducts turns "a,b" into ["a","b"] and "" into nil, trimming spaces so
// PRODUCTS="forgeos, vitxo" behaves the way anyone would expect from a Make variable.
func splitProducts(csv string) []string {
	if strings.TrimSpace(csv) == "" {
		return nil
	}
	parts := strings.Split(csv, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// countEndpoints reports how many endpoints the generated document holds.
func countEndpoints(j []byte) int {
	var doc struct {
		Endpoints []json.RawMessage `json:"endpoints"`
	}
	if err := json.Unmarshal(j, &doc); err != nil {
		return 0
	}
	return len(doc.Endpoints)
}
