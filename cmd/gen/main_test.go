package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestSplitProducts(t *testing.T) {
	cases := []struct {
		name string
		csv  string
		want []string
	}{
		{"plain", "a,b", []string{"a", "b"}},
		{"trims surrounding spaces", "forgeos, vitxo", []string{"forgeos", "vitxo"}},
		{"empty value is nil", "", nil},
		{"empty element is dropped", "a,,b", []string{"a", "b"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := splitProducts(c.csv); !reflect.DeepEqual(got, c.want) {
				t.Errorf("splitProducts(%q) = %v, want %v", c.csv, got, c.want)
			}
		})
	}
}

func runGen(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestMain_SpecFlagsMerge(t *testing.T) {
	out := filepath.Join(t.TempDir(), "endpoints.json")
	code, _, stderr := runGen(t, "-spec", "../../endpoints.yaml", "-spec", "testdata/sample.app.yaml", out)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Endpoints []Endpoint `json:"endpoints"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for _, e := range doc.Endpoints {
		if e.Path == "/api/app/whoami" && e.URLPattern == "/whoami" {
			return
		}
	}
	t.Fatalf("no /api/app/whoami -> /whoami route in %s", raw)
}

func TestMain_SpecDirSortedByName(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("b.yaml", "products: {b: {prefix: /b, backend: b}}\nbackends: {b: {host_default: x, host_env: B}}\n"+
		"endpoints: [{path: /p, method: GET, product: b, auth: public, input_headers: [Accept]}]\n")
	write("a.yaml", "products: {a: {prefix: /a, backend: a}}\nbackends: {a: {host_default: x, host_env: A}}\n"+
		"endpoints: [{path: /p, method: GET, product: a, auth: public, input_headers: [Accept]}]\n")
	write("notes.txt", "not a spec")
	out := filepath.Join(t.TempDir(), "endpoints.json")
	if code, _, stderr := runGen(t, "-spec-dir", dir, out); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	a, b := strings.Index(string(raw), `"/a/p"`), strings.Index(string(raw), `"/b/p"`)
	if a < 0 || b < 0 || a > b {
		t.Fatalf("want a.yaml before b.yaml, got %s", raw)
	}
}

func TestMain_CheckWritesNothing(t *testing.T) {
	out := filepath.Join(t.TempDir(), "endpoints.json")
	code, _, stderr := runGen(t, "-check", "-spec", "../../endpoints.yaml", "-spec", "testdata/sample.app.yaml", out)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("-check must write nothing, stat: %v", err)
	}
	code, _, stderr = runGen(t, "-check", "-spec", "testdata/sample.app.yaml", "-spec", "testdata/sample.app.yaml")
	if code == 0 || !strings.Contains(stderr, "sample.app.yaml") {
		t.Fatalf("want non-zero exit naming the file, got %d: %s", code, stderr)
	}
}

func TestMain_PositionalFormUnchanged(t *testing.T) {
	out := filepath.Join(t.TempDir(), "endpoints.json")
	if code, _, stderr := runGen(t, "testdata/sample.yaml", out); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/expected.json")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want)+"\n" {
		t.Errorf("positional output changed\n--- got ---\n%s", got)
	}
}
