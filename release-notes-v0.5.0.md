## Graphwake CI agent v0.5.0

Four more Usage Discovery sources: Amazon API Gateway, AWS Application Load Balancer, Envoy (and Istio) and Traefik. With them comes `--caller-map`, a local file that names callers your logs know only by an IP address or a key. The file and the raw values it maps never leave the machine.

Optional. Without `graphwake usage`, Graphwake still needs only your spec, and `upload` is unchanged in this release.

What the usage step sends is the same as before: the caller name, the endpoint as a path template, the call count and the last-seen day. Other than the one value you choose as the caller name, nothing from a request is sent: no body, header, query string or IP address. `--dry-run` prints the exact body first. Every error still exits 0.

### Highlights

- **`apigateway`** (also `api-gateway`, `apigw`): Amazon API Gateway access logs from CloudWatch Logs, for REST APIs and HTTP APIs, written in the printed format. The logged route is the template. A `$default` route or a greedy `{proxy+}` route has no template, so it counts as matching no endpoint. The caller is the Lambda authorizer's principal or context key. An API key id or a JWT `client_id` is only looked up in `--caller-map` and is never sent.
- **`alb`** (also `aws-alb`, `elb`): the access log files an AWS Application Load Balancer writes to S3, read as they are (`.log.gz`). The caller is chosen in this order:
  1. a `--caller-map` CIDR row that holds the client address;
  2. the user agent's first product, without its version (`checkout-service/2.4.1` gives `checkout-service`).

  A browser or a generic HTTP library (`okhttp`, `curl`, `python-requests`, `aws-sdk-*` and others) names no caller. An exact row such as `okhttp,payments-android` gives one a name. The client address and the raw user agent are never sent. Classic Load Balancer logs are not read.
- **`envoy`**: an Envoy access log in the printed `json_format`. The caller is the `X-Client-Id` header, or the mutual TLS subject's common name.
- **`envoy --mesh istio`** (`GRAPHWAKE_MESH=istio`): Istio sidecar logs written with the printed log provider and `Telemetry` resource.
  - The caller is the calling workload's SPIFFE id from mutual TLS, sent as `<namespace>/<service account>`. The trust domain is never sent.
  - Only the inbound (server) side counts, so a call is not counted twice. Outbound sidecar lines are left out and reported on the result line.
  - The sidecars need the printed provider, because Istio's default JSON log has no caller. Do not set `omitEmptyValues` on it.
- **`traefik`**: a Traefik access log written as JSON with the `X-Client-Id` header kept (`accessLog.format=json`, `accessLog.fields.headers.names.X-Client-Id=keep`). Traefik writes the header as `request_X-Client-Id`, and that member is the caller.
  - The basic auth user (`ClientUsername`; also the forward auth user when the middleware's `headerField` is set) is read only with `--caller-field ClientUsername`, because it may name a person.
  - The client address (`ClientHost`) is never sent. Only for a request without an `X-Client-Id` value, a `--caller-map` CIDR row can name it; a request the header names keeps that name.
- **`--caller-map <file>`** (`GRAPHWAKE_CALLER_MAP`), for every source: a CSV file of `match,name` rows.
  - `match` is an exact value or an address or CIDR prefix such as `10.2.0.0/16`. Exact rows compare the whole value, letter case included.
  - An exact row wins (the API key id or client id first, then the caller value), then the longest prefix that holds the client address (`alb`; `traefik` when the request has no `X-Client-Id`). For `alb` the prefix on the client address comes first.
  - A mapped name still goes through the withholding rules. An address no row matches is withheld as before.
  - A row that cannot be used stops the run before the input is read. Nothing is sent, the warning names the row number only, and the exit code is 0.
  - `--dry-run` adds `Mapped by caller map: N` and `Left unnamed: N`.
- **Gzip input in every preset.** An input that starts with the gzip magic bytes is read decompressed. Several `.gz` files joined with `cat` are one input. A compressed stream cut short or damaged keeps what was read, and the rest counts as one line that could not be read.

### Never sent

The `--caller-map` file and its rows are never sent. Neither are the values it maps:
- IP addresses (the `alb` client address, the `traefik` `ClientHost`);
- API key ids and JWT client ids (`apigateway`);
- raw user agents;
- the SPIFFE trust domain of an Istio caller.

The summary's closed field list is unchanged, and a test still fails if a field is added.

### Install

The GitHub Action, the GitLab template and the Azure DevOps task run `upload` only. Run `graphwake usage` with the Docker image or the binary. `graphwake usage query --source <preset>` prints the configuration or export command for each source (`--mesh istio` for Istio).

**Docker**

```sh
docker run --rm -e GRAPHWAKE_USAGE_KEY -v "$PWD:/w" -w /w ghcr.io/graphwake/agent:0.5.0 usage --source traefik --input access.log --dry-run
```

**Binary**

```sh
VERSION=0.5.0
BASE=https://github.com/graphwake/agent/releases/download/v$VERSION
ARCHIVE=graphwake_${VERSION}_linux_amd64.tar.gz
curl -fsSLO "$BASE/$ARCHIVE" && curl -fsSLO "$BASE/checksums.txt" &&
  sha256sum --check --ignore-missing checksums.txt &&
  tar -xzf "$ARCHIVE" graphwake &&
  cat alb-logs/*.log.gz | ./graphwake usage --source alb --caller-map callers.csv --dry-run
```

See the [README](https://github.com/graphwake/agent#usage-discovery-graphwake-usage) for every source, flag and output line.

### Assets

| Platform | amd64 | arm64 |
|---|---|---|
| Linux | `graphwake_0.5.0_linux_amd64.tar.gz` | `graphwake_0.5.0_linux_arm64.tar.gz` |
| macOS | `graphwake_0.5.0_darwin_amd64.tar.gz` | `graphwake_0.5.0_darwin_arm64.tar.gz` |
| Windows | `graphwake_0.5.0_windows_amd64.zip` | `graphwake_0.5.0_windows_arm64.zip` |

SHA-256 checksums are in `checksums.txt`. The multi-arch Docker image `ghcr.io/graphwake/agent:0.5.0` (also `:latest`) is published for `linux/amd64` and `linux/arm64`.

### Upgrade notes

- None required. Existing sources and flags work as in 0.4.0, and pipelines that pin 0.4.0 keep working.
- The new source names need a Graphwake server that accepts them for a usage source. An older server refuses the summary, and the agent warns and exits 0.
- The GitHub Action (`version` input), the GitLab template (image tag) and the Azure DevOps task (`agentVersion` input, task version 0.5.0, extension version 0.5.0) default to agent 0.5.0 from this release.
