package report

import (
	"bytes"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/graphwake/agent/internal/ingest"
)

// SARIF 2.1.0 (https://docs.oasis-open.org/sarif/sarif/v2.1.0/). Only the fields code scanning tools read are written.
const (
	sarifVersion = "2.1.0"
	sarifSchema  = "https://json.schemastore.org/sarif-2.1.0.json"
	// srcRoot is the base the spec's location is relative to: the repository root.
	srcRoot = "%SRCROOT%"
)

type sarifLog struct {
	Schema  string     `json:"$schema"`
	Version string     `json:"version"`
	Runs    []sarifRun `json:"runs"`
}

type sarifRun struct {
	Tool    sarifTool     `json:"tool"`
	Results []sarifResult `json:"results"`
}

type sarifTool struct {
	Driver sarifDriver `json:"driver"`
}

type sarifDriver struct {
	Name           string      `json:"name"`
	InformationURI string      `json:"informationUri"`
	Rules          []sarifRule `json:"rules"`
}

type sarifText struct {
	Text string `json:"text"`
}

type sarifRule struct {
	ID                   string        `json:"id"`
	ShortDescription     sarifText     `json:"shortDescription"`
	HelpURI              string        `json:"helpUri,omitempty"`
	DefaultConfiguration sarifRuleConf `json:"defaultConfiguration"`
}

type sarifRuleConf struct {
	Level string `json:"level"`
}

type sarifResult struct {
	RuleID    string          `json:"ruleId"`
	RuleIndex int             `json:"ruleIndex"`
	Level     string          `json:"level"`
	Message   sarifText       `json:"message"`
	Locations []sarifLocation `json:"locations"`
}

type sarifLocation struct {
	PhysicalLocation sarifPhysical `json:"physicalLocation"`
}

type sarifPhysical struct {
	ArtifactLocation sarifArtifact `json:"artifactLocation"`
	Region           *sarifRegion  `json:"region,omitempty"`
}

type sarifArtifact struct {
	URI       string `json:"uri"`
	URIBaseID string `json:"uriBaseId"`
}

type sarifRegion struct {
	StartLine int `json:"startLine"`
}

// sarifLevel maps the server's severity (any case) to a SARIF level; an unknown severity is a warning.
func sarifLevel(severity string) string {
	switch strings.ToLower(strings.TrimSpace(severity)) {
	case "error":
		return "error"
	case "info":
		return "note"
	}
	return "warning"
}

// sarifMessage is "<title>: <message> (<JSON path>)": the title alone when the message is empty or the same, and a
// note that the path is in the converted document for a Swagger 2.0 upload.
func sarifMessage(f ingest.Finding, converted bool) string {
	title, msg := strings.TrimSpace(f.Title), strings.TrimSpace(f.Message)
	text := title
	switch {
	case title == "":
		text = msg
	case msg != "" && msg != title:
		text = title + ": " + msg
	}
	if p := strings.TrimSpace(f.JSONPath); p != "" {
		if converted {
			p += ", path in the converted OpenAPI 3.0 document"
		}
		text += " (" + p + ")"
	}
	return text
}

// sarifURI is the spec's repository-relative path as a URI reference (forward slashes, percent-encoded).
func sarifURI(specPath string) string {
	return (&url.URL{Path: filepath.ToSlash(specPath)}).EscapedPath()
}

// WriteSARIF writes the draft's findings as a SARIF 2.1.0 file at path (creating its folder). specPath is the spec
// file relative to the repository root; every result points at it, with its line when the server sent one. A lint
// with no findings still gives a valid file with no results, so code scanning closes the alerts it had.
func WriteSARIF(path, specPath string, lint ingest.Lint) error {
	uri := sarifURI(specPath)
	rules := []sarifRule{}
	results := []sarifResult{}
	index := map[string]int{}
	for _, f := range lint.AllFindings {
		level := sarifLevel(f.Severity)
		i, seen := index[f.RuleID]
		if !seen {
			i = len(rules)
			index[f.RuleID] = i
			rules = append(rules, sarifRule{ID: f.RuleID, ShortDescription: sarifText{Text: f.Title}, HelpURI: f.HelpURI,
				DefaultConfiguration: sarifRuleConf{Level: level}})
		}
		loc := sarifPhysical{ArtifactLocation: sarifArtifact{URI: uri, URIBaseID: srcRoot}}
		// A converted Swagger 2.0 spec has no lines of its own: file only, whatever the finding says.
		if !lint.Converted && f.Line != nil && *f.Line >= 1 {
			loc.Region = &sarifRegion{StartLine: *f.Line}
		}
		results = append(results, sarifResult{RuleID: f.RuleID, RuleIndex: i, Level: level,
			Message: sarifText{Text: sarifMessage(f, lint.Converted)}, Locations: []sarifLocation{{PhysicalLocation: loc}}})
	}
	doc := sarifLog{Schema: sarifSchema, Version: sarifVersion, Runs: []sarifRun{{
		Tool:    sarifTool{Driver: sarifDriver{Name: "Graphwake", InformationURI: "https://graphwake.com", Rules: rules}},
		Results: results,
	}}}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return err
	}
	return writeAtomic(path, buf.Bytes())
}

// writeAtomic writes data to a temporary file in path's folder and renames it to path, so a reader never sees half a
// file and a failed write leaves no partial file behind.
func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".graphwake-*.sarif.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, err = tmp.Write(data)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(name, 0o644)
	}
	if err == nil {
		err = os.Rename(name, path)
	}
	if err != nil {
		os.Remove(name)
	}
	return err
}
