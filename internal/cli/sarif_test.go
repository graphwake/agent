package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// --- SARIF (--sarif / GRAPHWAKE_SARIF) ---

const (
	lintAbsent  = "<absent>"
	noFindings  = "the server did not return spec findings; no SARIF file written"
	notChecked  = "spec findings were not checked for this upload; no SARIF file written"
	sarifForURL = "--sarif needs a spec file, not a URL; no SARIF file written"
)

const twoFindings = `{"checked":true,"compared":true,"score":87,"newFindings":[],"allFindings":[` +
	`{"ruleId":"gw-security-no-auth","title":"Operation has no security","severity":"Error","message":"GET /orders has no security.",` +
	`"jsonPath":"$.paths['/orders'].get","line":12,"helpUri":"https://app.graphwake.com/services/1/quality"},` +
	`{"ruleId":"gw-design-no-example","title":"No example","severity":"Warning","message":"m","jsonPath":"$.a","line":null,` +
	`"helpUri":"https://app.graphwake.com/services/1/quality"}],"converted":false}`

// withLint is prOutcome with "lint" set to the raw JSON (lintAbsent: no "lint" field, like an old server).
func withLint(t *testing.T, answer, lint string) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(answer), &m); err != nil {
		t.Fatal(err)
	}
	if lint != lintAbsent {
		m["pullRequest"].(map[string]any)["lint"] = json.RawMessage(lint)
	}
	data, _ := json.Marshal(m)
	return string(data)
}

// repoSpec writes <repo>/api/openapi.json and returns the repository root and the spec path.
func repoSpec(t *testing.T) (repo, specPath string) {
	repo = t.TempDir()
	os.MkdirAll(filepath.Join(repo, "api"), 0o700)
	specPath = filepath.Join(repo, "api", "openapi.json")
	os.WriteFile(specPath, []byte(`{"openapi":"3.0.0"}`), 0o600)
	return repo, specPath
}

func sarifEnv(t *testing.T, base map[string]string, specPath, out string) map[string]string {
	base["GRAPHWAKE_SPEC"] = specPath
	base["GRAPHWAKE_SARIF"] = out
	return base
}

func readSarif(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("no SARIF file: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("SARIF not JSON: %s", data)
	}
	return doc
}

func sarifResults(t *testing.T, doc map[string]any) []any {
	t.Helper()
	return doc["runs"].([]any)[0].(map[string]any)["results"].([]any)
}

func TestSarifFlagAndEnv(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		args []string
		want string
	}{
		{"default off", nil, nil, ""},
		{"flag", nil, []string{"--sarif", " out/graphwake.sarif "}, "out/graphwake.sarif"},
		{"GRAPHWAKE_SARIF", map[string]string{"GRAPHWAKE_SARIF": "graphwake.sarif"}, nil, "graphwake.sarif"},
		{"flag wins", map[string]string{"GRAPHWAKE_SARIF": "env.sarif"}, []string{"--sarif", "flag.sarif"}, "flag.sarif"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, err := parseUpload(tt.args, envOf(tt.env))
			if err != nil || c.SARIF != tt.want {
				t.Fatalf("SARIF = %q err %v, want %q", c.SARIF, err, tt.want)
			}
		})
	}
	if !strings.Contains(uploadUsage, "[--sarif <file>]") {
		t.Fatalf("usage = %q", uploadUsage)
	}
}

func TestSarifWrittenOnGitHubPullRequest(t *testing.T) {
	b := newBackend(t)
	b.body = withLint(t, prOutcome("", "", "off", ""), twoFindings)
	repo, specPath := repoSpec(t)
	out := filepath.Join(t.TempDir(), "reports", "graphwake.sarif")
	line := b.run(t, run{env: sarifEnv(t, githubEnv("pull_request", privatePR(t), nil), specPath, out),
		git: fakeGit{"rev-parse --show-toplevel": repo}})
	if line != "graphwake: spec sent (pull request #42); SARIF file written (2 findings)" {
		t.Fatalf("out = %q", line)
	}
	if h := hintsOf(t, b.sent()[0]); h["sarif"] != true || h["commentFormat"] != "github" {
		t.Fatalf("hints %v", h)
	}
	results := sarifResults(t, readSarif(t, out))
	if len(results) != 2 {
		t.Fatalf("results = %v", results)
	}
	loc := results[0].(map[string]any)["locations"].([]any)[0].(map[string]any)["physicalLocation"].(map[string]any)
	if loc["artifactLocation"].(map[string]any)["uri"] != "api/openapi.json" || loc["region"].(map[string]any)["startLine"] != float64(12) {
		t.Fatalf("location = %v", loc)
	}
}

// Without git, the location is the --spec value as given (cleaned, forward slashes, no "./").
func TestSarifLocationWithoutGitIsTheSpecArgument(t *testing.T) {
	b := newBackend(t)
	b.body = withLint(t, prOutcome("", "", "off", ""), twoFindings)
	repo, _ := repoSpec(t)
	wd, _ := os.Getwd()
	if err := os.Chdir(repo); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chdir(wd) })
	out := filepath.Join(t.TempDir(), "graphwake.sarif")
	b.run(t, run{env: sarifEnv(t, githubEnv("pull_request", privatePR(t), nil), "./api//openapi.json", out)})
	loc := sarifResults(t, readSarif(t, out))[0].(map[string]any)["locations"].([]any)[0].(map[string]any)["physicalLocation"].(map[string]any)
	if loc["artifactLocation"].(map[string]any)["uri"] != "api/openapi.json" {
		t.Fatalf("location = %v", loc)
	}
}

func TestSarifNotRequestedWithoutTheFlag(t *testing.T) {
	b := newBackend(t)
	b.body = withLint(t, prOutcome("", "", "off", ""), twoFindings)
	if line := b.run(t, run{env: githubEnv("pull_request", privatePR(t), nil)}); line != "graphwake: spec sent (pull request #42)" {
		t.Fatalf("out = %q", line)
	}
	if _, has := hintsOf(t, b.sent()[0])["sarif"]; has {
		t.Fatalf("sarif sent without --sarif: %v", b.sent()[0])
	}
}

func TestOldServerWithoutLintWritesNothingAndWarns(t *testing.T) {
	for _, lint := range []string{lintAbsent, "null", `"oops"`} {
		t.Run(lint, func(t *testing.T) {
			b := newBackend(t)
			b.body = withLint(t, prOutcome("", "", "off", ""), lint)
			_, specPath := repoSpec(t)
			out := filepath.Join(t.TempDir(), "graphwake.sarif")
			line, code := b.exec(t, run{env: sarifEnv(t, githubEnv("pull_request", privatePR(t), nil), specPath, out)})
			if code != 0 || line != "::warning::graphwake: spec sent (pull request #42); "+noFindings {
				t.Fatalf("exit %d out = %q", code, line)
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Fatalf("SARIF file written: %v", err)
			}
		})
	}
	// An even older server sends no pull request outcome at all.
	b := newBackend(t)
	_, specPath := repoSpec(t)
	out := filepath.Join(t.TempDir(), "graphwake.sarif")
	line := b.run(t, run{env: sarifEnv(t, githubEnv("pull_request", privatePR(t), nil), specPath, out)})
	if line != "::warning::graphwake: spec sent (pull request #42); "+noFindings {
		t.Fatalf("out = %q", line)
	}
	// allFindings null although sarif was asked: no file either.
	b.body = withLint(t, prOutcome("", "", "off", ""), `{"checked":true,"compared":true,"score":100,"newFindings":[],"allFindings":null,"converted":false}`)
	if line := b.run(t, run{env: sarifEnv(t, githubEnv("pull_request", privatePR(t), nil), specPath, out)}); line != "::warning::graphwake: spec sent (pull request #42); "+noFindings {
		t.Fatalf("out = %q", line)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("SARIF file written: %v", err)
	}
}

func TestLintNotCheckedWritesNothingAndWarns(t *testing.T) {
	b := newBackend(t)
	b.body = withLint(t, prOutcome("", "", "off", ""), `{"checked":false,"compared":false,"score":null,"newFindings":[],"allFindings":null,"converted":false}`)
	_, specPath := repoSpec(t)
	out := filepath.Join(t.TempDir(), "graphwake.sarif")
	line := b.run(t, run{env: sarifEnv(t, githubEnv("pull_request", privatePR(t), nil), specPath, out)})
	if line != "::warning::graphwake: spec sent (pull request #42); "+notChecked {
		t.Fatalf("out = %q", line)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("SARIF file written: %v", err)
	}
}

func TestLintCheckedWithoutFindingsWritesEmptySarif(t *testing.T) {
	b := newBackend(t)
	b.body = withLint(t, prOutcome("", "", "off", ""), `{"checked":true,"compared":false,"score":100,"newFindings":[],"allFindings":[],"converted":false}`)
	_, specPath := repoSpec(t)
	out := filepath.Join(t.TempDir(), "graphwake.sarif")
	line := b.run(t, run{env: sarifEnv(t, githubEnv("pull_request", privatePR(t), nil), specPath, out)})
	if line != "graphwake: spec sent (pull request #42); SARIF file written (0 findings)" {
		t.Fatalf("out = %q", line)
	}
	if res := sarifResults(t, readSarif(t, out)); len(res) != 0 {
		t.Fatalf("results = %v", res)
	}
}

func TestLintNeverChangesExitCode(t *testing.T) {
	_, specPath := repoSpec(t)

	// Error findings, no --fail-on: exit 0.
	b := newBackend(t)
	b.body = withLint(t, prOutcome("", "", "off", ""), twoFindings)
	out := filepath.Join(t.TempDir(), "graphwake.sarif")
	if line, code := b.exec(t, run{env: sarifEnv(t, githubEnv("pull_request", privatePR(t), nil), specPath, out)}); code != 0 {
		t.Fatalf("exit %d with error findings, out %q", code, line)
	}

	// Error findings and a passed check: exit 0.
	b.body = withLint(t, prOutcome("", "", "passed", ""), twoFindings)
	if line, code := b.exec(t, run{env: sarifEnv(t, githubEnv("pull_request", privatePR(t), nil), specPath, out),
		args: []string{"--fail-on", "breaking"}}); code != 0 {
		t.Fatalf("exit %d with a passed check, out %q", code, line)
	}

	// A failed check still exits 1, and the file is still written.
	b = newBackend(t)
	b.body = withLint(t, prOutcome("upsert", "breaking", "failed", failedAffect), twoFindings)
	out = filepath.Join(t.TempDir(), "graphwake.sarif")
	line, code := b.exec(t, run{env: sarifEnv(t, githubEnv("pull_request", privatePR(t), nil), specPath, out),
		args: []string{"--fail-on", "affected"}})
	if code != 1 || line != "::warning::graphwake: spec sent (pull request #42); "+failedAffect+"; SARIF file written (2 findings)" {
		t.Fatalf("exit %d out %q", code, line)
	}
	if len(sarifResults(t, readSarif(t, out))) != 2 {
		t.Fatal("SARIF not written on a failed check")
	}

	// A failed check with a lint the agent cannot read: still exit 1, the comment is written, the line warns.
	b = newBackend(t)
	b.body = withLint(t, prOutcome("upsert", "breaking", "failed", failedAffect), `{"checked":"yes","allFindings":7}`)
	line, code = b.exec(t, run{env: sarifEnv(t, githubEnv("pull_request", privatePR(t), nil), specPath, filepath.Join(t.TempDir(), "x.sarif")),
		args: []string{"--fail-on", "affected"}})
	if code != 1 || line != "::warning::graphwake: spec sent (pull request #42); "+failedAffect+"; "+noFindings {
		t.Fatalf("exit %d out %q", code, line)
	}
	if len(b.ghWrites) != 1 || b.ghWrites[0] != "POST" {
		t.Fatalf("comment not written: %v", b.ghWrites)
	}

	// The file cannot be written: a warning, exit 0.
	b = newBackend(t)
	b.body = withLint(t, prOutcome("", "", "off", ""), twoFindings)
	blocker := filepath.Join(t.TempDir(), "file")
	os.WriteFile(blocker, []byte("x"), 0o600)
	bad := filepath.Join(blocker, "graphwake.sarif")
	line, code = b.exec(t, run{env: sarifEnv(t, githubEnv("pull_request", privatePR(t), nil), specPath, bad)})
	if code != 0 || line != "::warning::graphwake: spec sent (pull request #42); could not write the SARIF file "+bad {
		t.Fatalf("exit %d out %q", code, line)
	}
}

// GitLab gets no comment and no check, but the SARIF file works there too.
func TestSarifOnGitLabMergeRequest(t *testing.T) {
	b := newBackend(t)
	b.body = withLint(t, prOutcome("", "", "off", ""), twoFindings)
	_, specPath := repoSpec(t)
	out := filepath.Join(t.TempDir(), "graphwake.sarif")
	line := b.run(t, run{env: sarifEnv(t, map[string]string{"GITLAB_CI": "true", "CI_MERGE_REQUEST_IID": "3"}, specPath, out)})
	if line != "graphwake: spec sent (pull request #3); SARIF file written (2 findings)" {
		t.Fatalf("out = %q", line)
	}
	h := hintsOf(t, b.sent()[0])
	if h["sarif"] != true || h["commentFormat"] != nil || h["failOn"] != nil {
		t.Fatalf("hints %v", h)
	}
	readSarif(t, out)
}

// On GitLab with --fail-on and --sarif, the gate the server sends is still never applied.
func TestSarifOnGitLabStillIgnoresTheGate(t *testing.T) {
	b := newBackend(t)
	b.body = withLint(t, prOutcome("upsert", "breaking", "failed", failedAffect), twoFindings)
	_, specPath := repoSpec(t)
	out := filepath.Join(t.TempDir(), "graphwake.sarif")
	line := b.run(t, run{env: sarifEnv(t, map[string]string{"GITLAB_CI": "true", "CI_MERGE_REQUEST_IID": "3"}, specPath, out),
		args: []string{"--fail-on", "affected"}})
	if line != "WARNING graphwake: spec sent (pull request #3); SARIF file written (2 findings); "+failOnUnsupported {
		t.Fatalf("out = %q", line)
	}
}

// A live upload ignores --sarif without a word: no hint sent, no file, no warning.
func TestSarifIgnoredOnLiveUpload(t *testing.T) {
	b := newBackend(t)
	_, specPath := repoSpec(t)
	out := filepath.Join(t.TempDir(), "graphwake.sarif")
	b.ghTip = mainSHA
	b.ghPulls = `[]`
	push := writePayload(t, `{"head_commit":{"message":"direct"},"repository":{"default_branch":"main"}}`)
	line := b.run(t, run{env: sarifEnv(t, githubEnv("push", push, map[string]string{"GITHUB_REF": "refs/heads/main"}), specPath, out)})
	if line != "graphwake: spec sent (live)" {
		t.Fatalf("out = %q", line)
	}
	if _, has := b.sent()[0]["pullRequest"]; has {
		t.Fatalf("hints sent on a live upload: %v", b.sent()[0])
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("SARIF file written: %v", err)
	}
}

// A spec read from a URL has no file in the repository to point at: sarif is not asked for and the line says why.
func TestSarifWithSpecURLWritesNothing(t *testing.T) {
	b := newBackend(t)
	b.body = withLint(t, prOutcome("", "", "off", ""), twoFindings)
	out := filepath.Join(t.TempDir(), "graphwake.sarif")
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"openapi":"3.0.0"}`) }))
	defer app.Close()
	env := githubEnv("pull_request", privatePR(t), map[string]string{"GRAPHWAKE_SARIF": out, "GRAPHWAKE_SPEC": app.URL + "/swagger.json"})
	line := b.run(t, run{env: env})
	if line != "::warning::graphwake: spec sent (pull request #42); "+sarifForURL {
		t.Fatalf("out = %q", line)
	}
	if _, has := hintsOf(t, b.sent()[0])["sarif"]; has {
		t.Fatalf("sarif asked for a URL spec: %v", b.sent()[0])
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("SARIF file written: %v", err)
	}
}

func sarifURIOf(t *testing.T, out string) string {
	t.Helper()
	loc := sarifResults(t, readSarif(t, out))[0].(map[string]any)["locations"].([]any)[0].(map[string]any)["physicalLocation"].(map[string]any)
	return loc["artifactLocation"].(map[string]any)["uri"].(string)
}

// Without git, an absolute --spec inside the working folder (the repository root in CI) is made relative to it.
func TestSarifAbsoluteSpecWithoutGitIsRelativeToTheWorkingFolder(t *testing.T) {
	b := newBackend(t)
	b.body = withLint(t, prOutcome("", "", "off", ""), twoFindings)
	repo, specPath := repoSpec(t)
	wd, _ := os.Getwd()
	if err := os.Chdir(repo); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chdir(wd) })
	out := filepath.Join(t.TempDir(), "graphwake.sarif")
	b.run(t, run{env: sarifEnv(t, githubEnv("pull_request", privatePR(t), nil), specPath, out)})
	if uri := sarifURIOf(t, out); uri != "api/openapi.json" {
		t.Fatalf("uri = %q", uri)
	}
}

// git answers, but the spec is outside the repository and the working folder: the --spec value as given.
func TestSarifSpecOutsideTheRepositoryKeepsTheSpecArgument(t *testing.T) {
	b := newBackend(t)
	b.body = withLint(t, prOutcome("", "", "off", ""), twoFindings)
	_, specPath := repoSpec(t)
	other := t.TempDir()
	out := filepath.Join(t.TempDir(), "graphwake.sarif")
	b.run(t, run{env: sarifEnv(t, githubEnv("pull_request", privatePR(t), nil), specPath, out),
		git: fakeGit{"rev-parse --show-toplevel": other}})
	if uri, want := sarifURIOf(t, out), (&url.URL{Path: filepath.ToSlash(specPath)}).EscapedPath(); uri != want {
		t.Fatalf("uri = %q, want %q", uri, want)
	}
}
