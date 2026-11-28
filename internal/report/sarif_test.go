package report

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/graphwake/agent/internal/ingest"
)

func intp(i int) *int { return &i }

func writeAndRead(t *testing.T, specPath string, lint ingest.Lint) (string, map[string]any) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "out", "graphwake.sarif")
	if err := WriteSARIF(path, specPath, lint); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("not JSON: %s", data)
	}
	return string(data), doc
}

func runOf(t *testing.T, doc map[string]any) map[string]any {
	t.Helper()
	runs, _ := doc["runs"].([]any)
	if len(runs) != 1 {
		t.Fatalf("runs = %v", doc["runs"])
	}
	return runs[0].(map[string]any)
}

func TestWriteSARIF_Shape(t *testing.T) {
	lint := ingest.Lint{Checked: true, AllFindings: []ingest.Finding{
		{RuleID: "gw-security-no-auth", Title: "Operation has no security", Severity: "Error",
			Message: "GET /orders has no security requirement.", JSONPath: "$.paths['/orders'].get", Line: intp(12), HelpURI: "https://h/1"},
		{RuleID: "gw-design-no-example", Title: "No example", Severity: "warning", Message: "m2", JSONPath: "$.a", Line: intp(3), HelpURI: "https://h/1"},
		{RuleID: "gw-security-no-auth", Title: "Operation has no security", Severity: "Error", Message: "m3", JSONPath: "$.b", Line: intp(30), HelpURI: "https://h/1"},
		{RuleID: "gw-design-no-description", Title: "No description", Severity: "INFO", Message: "", JSONPath: "$.info", Line: intp(1), HelpURI: "https://h/1"},
	}}
	raw, doc := writeAndRead(t, "api docs/openapi.yaml", lint)
	if doc["version"] != "2.1.0" || !strings.Contains(doc["$schema"].(string), "sarif-2.1.0") {
		t.Fatalf("version %v schema %v", doc["version"], doc["$schema"])
	}
	run := runOf(t, doc)
	driver := run["tool"].(map[string]any)["driver"].(map[string]any)
	if driver["name"] != "Graphwake" {
		t.Fatalf("driver = %v", driver)
	}
	rules := driver["rules"].([]any)
	if len(rules) != 3 {
		t.Fatalf("one rule per rule id, got %v", rules)
	}
	r0 := rules[0].(map[string]any)
	if r0["id"] != "gw-security-no-auth" || r0["shortDescription"].(map[string]any)["text"] != "Operation has no security" ||
		r0["helpUri"] != "https://h/1" {
		t.Fatalf("rule 0 = %v", r0)
	}
	results := run["results"].([]any)
	if len(results) != 4 {
		t.Fatalf("results = %v", results)
	}
	levels := []string{}
	for i, x := range results {
		res := x.(map[string]any)
		levels = append(levels, res["level"].(string))
		if int(res["ruleIndex"].(float64)) >= len(rules) || rules[int(res["ruleIndex"].(float64))].(map[string]any)["id"] != res["ruleId"] {
			t.Errorf("result %d ruleIndex does not point at its rule: %v", i, res)
		}
	}
	if strings.Join(levels, ",") != "error,warning,error,note" {
		t.Fatalf("levels = %v", levels)
	}
	first := results[0].(map[string]any)
	if first["ruleId"] != "gw-security-no-auth" {
		t.Fatalf("result 0 = %v", first)
	}
	if text := first["message"].(map[string]any)["text"]; text != "Operation has no security: GET /orders has no security requirement. ($.paths['/orders'].get)" {
		t.Fatalf("message = %q", text)
	}
	// An empty message falls back to the title alone.
	if text := results[3].(map[string]any)["message"].(map[string]any)["text"]; text != "No description ($.info)" {
		t.Fatalf("message without text = %q", text)
	}
	loc := first["locations"].([]any)[0].(map[string]any)["physicalLocation"].(map[string]any)
	art := loc["artifactLocation"].(map[string]any)
	if art["uri"] != "api%20docs/openapi.yaml" || art["uriBaseId"] != "%SRCROOT%" {
		t.Fatalf("artifactLocation = %v", art)
	}
	if loc["region"].(map[string]any)["startLine"] != float64(12) {
		t.Fatalf("region = %v", loc["region"])
	}
	for _, banned := range []string{"vacuum", "spectral", "quobix"} {
		if strings.Contains(strings.ToLower(raw), banned) {
			t.Fatalf("third-party engine name %q in the SARIF", banned)
		}
	}
}

func TestWriteSARIF_NoLineGivesFileOnlyLocation(t *testing.T) {
	lint := ingest.Lint{Checked: true, Converted: true, AllFindings: []ingest.Finding{
		{RuleID: "r1", Title: "T1", Severity: "Warning", Message: "m", JSONPath: "$.x", Line: nil, HelpURI: "h"},
		{RuleID: "r2", Title: "T2", Severity: "Warning", Message: "m", JSONPath: "$.y", Line: intp(0), HelpURI: "h"},
		{RuleID: "r3", Title: "T3", Severity: "Warning", Message: "m", JSONPath: "$.z", Line: intp(-4), HelpURI: "h"},
		// Converted: file only even when a line is sent.
		{RuleID: "r4", Title: "T4", Severity: "Warning", Message: "m", JSONPath: "$.w", Line: intp(7), HelpURI: "h"},
	}}
	_, doc := writeAndRead(t, "swagger.json", lint)
	for i, x := range runOf(t, doc)["results"].([]any) {
		res := x.(map[string]any)
		loc := res["locations"].([]any)[0].(map[string]any)["physicalLocation"].(map[string]any)
		if _, has := loc["region"]; has {
			t.Errorf("result %d has a region: %v", i, loc)
		}
		if loc["artifactLocation"].(map[string]any)["uri"] != "swagger.json" {
			t.Errorf("result %d location = %v", i, loc)
		}
		// A converted Swagger 2.0 spec: the path is in the converted document.
		if text := res["message"].(map[string]any)["text"].(string); !strings.HasSuffix(text, ", path in the converted OpenAPI 3.0 document)") {
			t.Errorf("result %d message = %q", i, text)
		}
	}
}

// Checked with no findings still gives a valid file, with "results": [] and "rules": [] (never null), so code scanning
// closes the old alerts.
func TestWriteSARIF_NoFindingsWritesEmptyResults(t *testing.T) {
	raw, doc := writeAndRead(t, "openapi.json", ingest.Lint{Checked: true, AllFindings: []ingest.Finding{}})
	if !strings.Contains(raw, `"results": []`) || !strings.Contains(raw, `"rules": []`) || strings.Contains(raw, "null") {
		t.Fatalf("sarif = %s", raw)
	}
	if res := runOf(t, doc)["results"].([]any); len(res) != 0 {
		t.Fatalf("results = %v", res)
	}
}

func TestWriteSARIF_UnwritablePathIsAnError(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "file")
	os.WriteFile(blocker, []byte("x"), 0o600)
	if err := WriteSARIF(filepath.Join(blocker, "out.sarif"), "openapi.json", ingest.Lint{Checked: true}); err == nil {
		t.Fatal("want an error writing under a file")
	}
}

// A converted spec never gets a region, even with a line; the same finding unconverted does.
func TestWriteSARIF_ConvertedNeverHasARegion(t *testing.T) {
	f := []ingest.Finding{{RuleID: "r", Title: "T", Severity: "Error", JSONPath: "$.x", Line: intp(7), HelpURI: "h"}}
	for _, converted := range []bool{true, false} {
		raw, _ := writeAndRead(t, "swagger.json", ingest.Lint{Checked: true, Converted: converted, AllFindings: f})
		if has := strings.Contains(raw, `"startLine"`); has == converted {
			t.Errorf("converted %v: startLine present %v: %s", converted, has, raw)
		}
	}
}

// The file is written through a temporary file and a rename: an old file is replaced, nothing else is left.
func TestWriteSARIF_AtomicReplaceLeavesNoTempFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "graphwake.sarif")
	os.WriteFile(path, []byte("old"), 0o600)
	if err := WriteSARIF(path, "openapi.json", ingest.Lint{Checked: true, AllFindings: []ingest.Finding{}}); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != "graphwake.sarif" {
		t.Fatalf("folder = %v", entries)
	}
	if data, _ := os.ReadFile(path); !strings.Contains(string(data), `"version": "2.1.0"`) {
		t.Fatalf("file = %s", data)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o644 {
		t.Fatalf("mode = %v", info.Mode())
	}
}
