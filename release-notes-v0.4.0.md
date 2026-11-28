## Graphwake CI agent v0.4.0

Spec findings as SARIF. Graphwake checks every pull request's OpenAPI spec against a fixed set of security and design rules. With `--sarif <file>` the agent writes the spec's findings to a SARIF 2.1.0 file, so GitHub code scanning (or any SARIF viewer) shows them next to the code.

Optional. Without `--sarif` nothing changes.

The agent still **never fails your pipeline unless you turn on `--fail-on`**, and spec findings never fail it: `--fail-on` is about breaking changes only, and nothing about the SARIF file changes the exit code.

### Highlights

- **`--sarif <file>`** (`GRAPHWAKE_SARIF`) on an open pull request build, on every CI (GitHub, Azure DevOps, GitLab, Jenkins, Bitbucket, or any CI with `--pr`). The agent asks Graphwake for the findings with the upload and writes the file from the answer. On default-branch builds, merges and closed pull requests the setting is ignored without a word.
- **Every finding of the pull request's spec**, up to 500 with the most severe first, not only the ones the pull request adds: code scanning works out what is new itself. Rules turned off in Graphwake are left out. A spec with no findings still gets a file with no results, so code scanning closes the alerts it had.
- **The file:** the tool is `Graphwake`; each rule has its Graphwake rule id, its title and a link to the service's Spec quality page. `Error` is the level `error`, `Warning` is `warning`, `Info` is `note`. Each result's message is `<title>: <what was found> (<JSON path>)` and points at the spec file relative to the repository root (from `git rev-parse --show-toplevel`; without git, relative to the folder the agent runs in), with the line when Graphwake knows it. A Swagger 2.0 spec is converted to OpenAPI 3.0 on arrival, so its results point at the file only and the JSON path is in the converted document.
- **One line, as always.** The result line gets `SARIF file written (N findings)`, or a warning when no file is written: the Graphwake server returns no findings (an older server, or an AsyncAPI service), the findings were not checked for this upload, `--spec` is a URL or a file outside the repository (there is no repository file to point at), or the file cannot be written. Whenever no file is written, a file an earlier build left at the path is removed.

### Also in this release: Free plan and archived services

Graphwake now has a Free plan and lets Admins archive services. Two new warnings, printed on the result line like the others (the pipeline still passes):

- `the workspace is over the Free plan's endpoint limit, spec not sent`: HTTP 402 `over_free_limit`. The workspace is on the Free plan above its endpoint limit. Archive services or choose a plan in the dashboard.
- `this service is archived in Graphwake, spec not sent`: HTTP 409 `service_archived`. Unarchive it in the dashboard to send specs again.

### Install

**GitHub Actions, with code scanning**

```yaml
permissions:
  contents: read
  pull-requests: write
  security-events: write
  actions: read # private repositories only, for upload-sarif

jobs:
  api-spec:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      # ... build and produce openapi.json
      - uses: graphwake/agent/github-action@v0.4.0
        env:
          GRAPHWAKE_SARIF: graphwake.sarif
        with:
          spec: openapi.json
          key: ${{ secrets.GRAPHWAKE_KEY }}
      - uses: github/codeql-action/upload-sarif@v4
        if: ${{ !cancelled() && hashFiles('graphwake.sarif') != '' }}
        with:
          sarif_file: graphwake.sarif
          category: graphwake
```

The `if` skips the upload when no file was written (default-branch builds, closed pull requests, a warning) and still uploads after a failed `fail-on` check. Private and internal repositories need GitHub Code Security enabled for code scanning.

**Binary**

```sh
VERSION=0.4.0
BASE=https://github.com/graphwake/agent/releases/download/v$VERSION
ARCHIVE=graphwake_${VERSION}_linux_amd64.tar.gz
curl -fsSLO "$BASE/$ARCHIVE" && curl -fsSLO "$BASE/checksums.txt" &&
  sha256sum --check --ignore-missing checksums.txt &&
  tar -xzf "$ARCHIVE" graphwake &&
  ./graphwake upload --spec openapi.json --sarif graphwake.sarif || echo "graphwake: agent not run, spec not sent"
```

See the [README](https://github.com/graphwake/agent#spec-findings-as-sarif---sarif) for every output line.

### Assets

| Platform | amd64 | arm64 |
|---|---|---|
| Linux | `graphwake_0.4.0_linux_amd64.tar.gz` | `graphwake_0.4.0_linux_arm64.tar.gz` |
| macOS | `graphwake_0.4.0_darwin_amd64.tar.gz` | `graphwake_0.4.0_darwin_arm64.tar.gz` |
| Windows | `graphwake_0.4.0_windows_amd64.zip` | `graphwake_0.4.0_windows_arm64.zip` |

SHA-256 checksums are in `checksums.txt`. The multi-arch Docker image `ghcr.io/graphwake/agent:0.4.0` (also `:latest`) is published for `linux/amd64` and `linux/arm64`.

### Upgrade notes

- None required. Without `--sarif` the agent works as 0.3.0 did; pipelines that pin 0.3.0 keep working.
- `--sarif` needs a Graphwake server that returns spec findings. With an older server the agent warns and writes no file.
- The GitHub Action (`version` input), the GitLab template (image tag) and the Azure DevOps task (`agentVersion` input, task version 0.4.0, extension version 0.4.0) default to agent 0.4.0 from this release. The action and the task get a `sarif` input of their own in a later step; until then, set `GRAPHWAKE_SARIF` in the step's environment as above.
