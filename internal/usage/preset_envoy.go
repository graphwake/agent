package usage

import (
	"io"
	"regexp"
	"strings"
)

// envoyQuery is the Envoy access log that the envoy preset reads.
const envoyQuery = `# Envoy: add this access log to the HTTP connection manager of the listener that
# receives the calls, then send the file. One JSON object per line.
access_log:
- name: envoy.access_loggers.file
  typed_config:
    "@type": type.googleapis.com/envoy.extensions.access_loggers.file.v3.FileAccessLog
    path: /var/log/envoy/usage.log
    log_format:
      json_format:
        time: "%START_TIME%"
        method: "%REQ(:METHOD)%"
        host: "%REQ(:AUTHORITY)%"
        path: "%REQ(X-ENVOY-ORIGINAL-PATH?:PATH)%"
        caller: "%REQ(X-CLIENT-ID)%"
# "caller" names the calling service: a header you set at the edge, as above, or
# %DOWNSTREAM_PEER_SUBJECT% for mutual TLS (its common name is sent; a subject with a
# UID, DC, emailAddress or E part is withheld whole). The path is the one the caller
# sent, before any rewrite; its query string is dropped before matching.
# Istio sidecars: graphwake usage query --source envoy --mesh istio
`

// istioQuery is the Istio configuration that writes the sidecar log the envoy preset reads with --mesh istio.
const istioQuery = `# Istio: log the inbound (server) side of each sidecar as JSON with the fields Graphwake
# reads, then export the sidecar logs and send the file. Istio's default JSON access log
# has no peer identity, so add this provider (meshConfig in IstioOperator or Helm
# values; the mesh key of the istio ConfigMap) ...
meshConfig:
  extensionProviders:
  - name: graphwake-usage
    envoyFileAccessLog:
      path: /dev/stdout
      logFormat:
        labels:
          start_time: "%START_TIME%"
          method: "%REQ(:METHOD)%"
          authority: "%REQ(:AUTHORITY)%"
          path: "%REQ(X-ENVOY-ORIGINAL-PATH?:PATH)%"
          upstream_cluster: "%UPSTREAM_CLUSTER_RAW%"
          downstream_peer_uri_san: "%DOWNSTREAM_PEER_URI_SAN%"
# Do not set omitEmptyValues: a line without downstream_peer_uri_san is not read.
# ... and turn it on for the server side only, so that a call is logged once (or add this
# accessLogging entry to your existing mesh-wide Telemetry resource):
---
apiVersion: telemetry.istio.io/v1
kind: Telemetry
metadata:
  name: graphwake-usage
  namespace: istio-system
spec:
  accessLogging:
  - providers:
    - name: graphwake-usage
    match:
      mode: SERVER
# The caller is the calling workload's SPIFFE id from mutual TLS:
# spiffe://cluster.local/ns/shop/sa/checkout is sent as shop/checkout (the trust domain
# is not sent). Without mutual TLS a request has no caller name.
# A line whose upstream_cluster is outbound (outbound|..., PassthroughCluster,
# BlackHoleCluster) is left out and counted, so a client-side log never counts twice.
# Export the sidecar logs of the last 7 days, for example:
#   kubectl logs -n <namespace> -l app=<app> -c istio-proxy --since=168h --tail=-1 > istio-usage.jsonl
# (--tail=-1: with -l kubectl keeps only 10 lines per pod otherwise; for more than 5
# pods add --max-log-requests=<number of pods>.)
# Lines that are not access log lines are skipped and counted.
`

// envoyPreset reads an Envoy access log written in envoyQuery's json_format, one JSON object per line; with
// --mesh istio, an Istio sidecar log written with istioQuery's labels. A line in another format is skipped and
// counted.
var envoyPreset = Preset{Name: "envoy", DefaultKind: "service", Parse: parseEnvoy, Query: envoyQuery,
	MeshQueries: map[string]string{"istio": istioQuery}}

// envoyFields are the members of a line in each mode: plain Envoy, and Istio (Istio's default JSON keys, plus
// downstream_peer_uri_san).
type envoyFields struct{ time, method, host, path, caller string }

var (
	envoyPlain = envoyFields{time: "time", method: "method", host: "host", path: "path", caller: "caller"}
	envoyIstio = envoyFields{time: "start_time", method: "method", host: "authority", path: "path", caller: "downstream_peer_uri_san"}
)

func parseEnvoy(r io.Reader, opts ParseOptions, emit func(Record)) (ParseResult, error) {
	istio := opts.Mesh == "istio"
	fields := envoyPlain
	if istio {
		fields = envoyIstio
	}
	defaultCaller := opts.CallerField == ""
	if !defaultCaller {
		fields.caller = opts.CallerField
	}
	br, _, ok, err := openInput(r)
	if err != nil || !ok {
		return finish("envoy", 0, 0, err)
	}
	// Line by line, never as one JSON array: the log is lines.
	var read, skipped, outbound int64
	err = eachLine(br, func(line []byte) bool {
		if line == nil { // longer than maxLineBytes
			skipped++
			return true
		}
		rec, out, ok := envoyRecord(line, fields, istio, defaultCaller)
		switch {
		case !ok:
			skipped++
		case out:
			outbound++
		default:
			emit(rec)
			read++
		}
		return true
	})
	// An input of outbound lines only is no input the preset cannot read: the CLI says which log to collect.
	res, err := finish("envoy", read+outbound, skipped, err)
	res.Outbound = outbound
	return res, err
}

// envoyRecord reads one line. Envoy writes null (v1.39) or "-" (its documented mark) for an operator without a
// value; both are no value. The query string of the path is dropped (tableRecord). With istio, a line without the
// downstream_peer_uri_san member is not read, whatever --caller-field names (see below). With istio, a line whose upstream cluster is
// outbound is reported (outbound) and not read further, and the caller is the SPIFFE id reduced to
// <namespace>/<service account>: the default member names no caller unless it holds such an id, and a
// --caller-field member holding a SPIFFE id is reduced in the same way. The raw URI is never the caller.
func envoyRecord(line []byte, fields envoyFields, istio, defaultCaller bool) (rec Record, outbound, ok bool) {
	o, ok := decodeObject(line)
	if !ok {
		return Record{}, false, false
	}
	f := rowFields{get: o.get}
	r := Record{
		Caller: strings.TrimSpace(noDash(f.field(fields.caller))),
		Kind:   "service",
		Method: noDash(f.field(fields.method)),
		Host:   noDash(f.field(fields.host)),
		Path:   f.field(fields.path),
	}
	day := f.field(fields.time)
	cluster := ""
	if istio {
		cluster = f.field("upstream_cluster")
	}
	if f.bad {
		return Record{}, false, false
	}
	// Istio's own default JSON log (written next to the Graphwake provider's) has no peer member: such a line is
	// not one of ours, and reading it would count the call a second time. This holds with --caller-field too.
	if istio && !o.has(envoyIstio.caller) {
		return Record{}, false, false
	}
	if istio {
		if isOutboundCluster(cluster) {
			return Record{}, true, true
		}
		if name, ok := spiffeName(r.Caller); ok {
			r.Caller = name
		} else if defaultCaller || strings.HasPrefix(strings.ToLower(r.Caller), "spiffe:") {
			r.Caller = ""
		}
	}
	rec, ok = tableRecord(r, "", day)
	return rec, false, ok
}

// has reports whether the object has a member of that name, compared ignoring case as get looks members up.
func (o jsonObject) has(name string) bool {
	for k := range o {
		if strings.EqualFold(k, name) {
			return true
		}
	}
	return false
}

// isOutboundCluster reports whether an Istio sidecar line was written for the client side of a call: its upstream
// cluster is an outbound service cluster ("outbound|8080||orders.shop.svc.cluster.local") or one of the clusters
// Istio sends unknown outbound traffic to. The inbound side ("inbound|8080||", InboundPassthroughCluster) and a line
// without a cluster are read.
func isOutboundCluster(cluster string) bool {
	return strings.HasPrefix(cluster, "outbound|") || cluster == "PassthroughCluster" || cluster == "BlackHoleCluster"
}

var (
	// k8sNamespace is a Kubernetes namespace name (an RFC 1123 label); k8sServiceAccount a service account name (an
	// RFC 1123 subdomain).
	k8sNamespace      = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	k8sServiceAccount = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)
	// spiffeTrustDomain is a SPIFFE trust domain: lower-case letters, digits, '.', '-' and '_'.
	spiffeTrustDomain = regexp.MustCompile(`^[a-z0-9._-]+$`)
)

// spiffeName turns an Istio workload's SPIFFE id, spiffe://<trust domain>/ns/<namespace>/sa/<service account>, into
// "<namespace>/<service account>"; the trust domain is dropped. ok is false for anything else, such as an empty
// value, another URI, two URIs (Envoy joins a certificate's URI SANs with ","), a path with more or fewer segments,
// or a name Kubernetes would not allow.
func spiffeName(uri string) (string, bool) {
	rest, ok := strings.CutPrefix(uri, "spiffe://")
	if !ok {
		return "", false
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 5 || parts[1] != "ns" || parts[3] != "sa" || !spiffeTrustDomain.MatchString(parts[0]) ||
		!k8sNamespace.MatchString(parts[2]) || !k8sServiceAccount.MatchString(parts[4]) {
		return "", false
	}
	return parts[2] + "/" + parts[4], true
}
