package cli

import (
	"strings"
	"testing"
)

// envoyEntry is a line of the json_format `usage query --source envoy` prints, as Envoy v1.39 writes it.
func envoyEntry(method, path, caller string) string {
	return `{"caller":` + caller + `,"host":"api.example.com","method":"` + method + `","path":"` + path +
		`","time":"2026-12-01T08:57:31.734Z"}` + "\n"
}

// istioEntry is a line of the labels `usage query --source envoy --mesh istio` prints.
func istioEntry(cluster, path, san string) string {
	return `{"authority":"orders.shop.svc.cluster.local:8080","downstream_peer_uri_san":` + san + `,"method":"GET","path":"` +
		path + `","start_time":"2026-12-01T09:01:13.941Z","upstream_cluster":"` + cluster + `"}` + "\n"
}

const inbound = "inbound|8080||"

// The query string of a logged path is dropped before matching: it is neither sent nor in the dry run's list of
// paths that matched no endpoint.
func TestEnvoy_QueryStringNeverSentOrShown(t *testing.T) {
	input := envoyEntry("GET", "/orders/1?token=SECRET-TOKEN-1", `"checkout-web"`) +
		envoyEntry("GET", "/unknown/1?token=SECRET-TOKEN-2", `"checkout-web"`) +
		envoyEntry("GET", "/unknown?SECRET-TOKEN-3", `"checkout-web"`) +
		envoyEntry("GET", "/orders/2", `null`) +
		envoyEntry("GET", "/orders/3", `"-"`)
	b := newBackend(t)
	b.usageRun(t, run{args: []string{"--source", "envoy", "--service", "orders", "--input", writeInput(t, input)}}, false)
	snap, rows := albRows(t, b)
	if len(rows) != 1 || rows["checkout-web"] != 1 || snap.UnmatchedRequests != 2 || snap.AnonymousRequests != 2 ||
		snap.Preset != "envoy" || snap.Rows[0].CallerKind != "service" {
		t.Fatalf("snapshot %+v", snap)
	}
	dry := b.usageRun(t, run{args: []string{"--source", "envoy", "--service", "orders", "--input", writeInput(t, input), "--dry-run"}}, true)
	if !strings.Contains(dry, "/unknown") {
		t.Fatalf("dry run lacks the unmatched path:\n%s", dry)
	}
	for _, text := range []string{string(b.usagePosts[0].Body), dry} {
		for _, never := range []string{"SECRET-TOKEN", "token", "?"} {
			if strings.Contains(text, never) {
				t.Errorf("%q leaked into %s", never, text)
			}
		}
	}
}

// Istio: the caller is <namespace>/<service account> of the calling workload's SPIFFE id; the trust domain and the
// URI are never sent or shown; outbound sidecar lines are left out and said so.
func TestIstio_SendsNamespaceAndServiceAccountOnly(t *testing.T) {
	input := istioEntry(inbound, "/orders/9?expand=lines", `"spiffe://acme-prod.example/ns/shop/sa/checkout"`) +
		istioEntry(inbound, "/orders/9", `"spiffe://acme-prod.example/ns/shop/sa/checkout"`) +
		istioEntry(inbound, "/orders/10", `null`) +
		istioEntry(inbound, "/orders/11", `"spiffe://acme-prod.example/ns/shop/sa/checkout/extra"`) +
		istioEntry("outbound|8080||catalog.shop.svc.cluster.local", "/orders/12", `"spiffe://acme-prod.example/ns/shop/sa/checkout"`)
	b := newBackend(t)
	out := b.usageRun(t, run{args: []string{"--source", "envoy", "--mesh", "istio", "--service", "orders", "--input", writeInput(t, input)}}, false)
	if !strings.HasSuffix(out, " 2 requests had no caller name. 1 outbound sidecar line was left out (only the inbound log counts).") {
		t.Errorf("out = %q", out)
	}
	snap, rows := albRows(t, b)
	if len(rows) != 1 || rows["shop/checkout"] != 2 || snap.AnonymousRequests != 2 {
		t.Fatalf("snapshot %+v", snap)
	}
	dry := b.usageRun(t, run{args: []string{"--source", "envoy", "--service", "orders", "--input", writeInput(t, input), "--dry-run"},
		env: map[string]string{"GRAPHWAKE_MESH": "istio"}}, true)
	if !strings.Contains(dry, `"caller":"shop/checkout"`) || !strings.Contains(dry, "1 outbound sidecar line was left out (only the inbound log counts).\n") {
		t.Fatalf("dry run =\n%s", dry)
	}
	for _, text := range []string{string(b.usagePosts[0].Body), dry} {
		for _, never := range []string{"acme-prod", "spiffe", "expand"} {
			if strings.Contains(text, never) {
				t.Errorf("%q leaked into %s", never, text)
			}
		}
	}

	// Only outbound lines: nothing is sent, and the warning says which log to collect.
	b = newBackend(t)
	out = b.usageRun(t, run{args: []string{"--source", "envoy", "--mesh", "istio", "--service", "orders", "--input",
		writeInput(t, istioEntry("outbound|8080||catalog.shop.svc.cluster.local", "/orders/12", `null`))}}, false)
	if out != "WARNING graphwake: usage not sent: the input held only outbound sidecar lines; collect the inbound (server) "+
		"sidecar log (see graphwake usage query --source envoy --mesh istio)" || len(b.usagePosts) != 0 {
		t.Fatalf("out = %q, %d posts", out, len(b.usagePosts))
	}

	// Only outbound lines and a few that cannot be read: still the outbound hint, not "could not be read".
	b = newBackend(t)
	out = b.usageRun(t, run{args: []string{"--source", "envoy", "--mesh", "istio", "--service", "orders", "--input",
		writeInput(t, "not a line\n"+istioEntry("outbound|8080||catalog.shop.svc.cluster.local", "/orders/12", `null`)+"[error] x\n")}}, false)
	if out != "WARNING graphwake: usage not sent: the input held only outbound sidecar lines; collect the inbound (server) "+
		"sidecar log (see graphwake usage query --source envoy --mesh istio)" || len(b.usagePosts) != 0 {
		t.Fatalf("outbound and unreadable: out = %q, %d posts", out, len(b.usagePosts))
	}
}

// --mesh (or GRAPHWAKE_MESH) is for the envoy preset only and takes only "istio". Anything else is a warning, exit
// code 0 and nothing fetched or sent, for sending and for usage query alike.
func TestMeshFlagRejectedForOtherSources(t *testing.T) {
	for _, c := range []struct {
		args []string
		env  map[string]string
		want string
	}{
		{[]string{"--source", "alb", "--mesh", "istio"}, nil, "--mesh works only with --source envoy"},
		{[]string{"--source", "nginx"}, map[string]string{"GRAPHWAKE_MESH": "istio"}, "--mesh works only with --source envoy"},
		{[]string{"--source", "generic", "--mesh", "linkerd"}, nil, "--mesh works only with --source envoy"},
		{[]string{"--source", "envoy", "--mesh", "linkerd"}, nil, `--mesh takes only "istio"`},
		{[]string{"--source", "envoy"}, map[string]string{"GRAPHWAKE_MESH": "gwu_secretlooking"}, `--mesh takes only "istio"`},
	} {
		b := newBackend(t)
		input := writeInput(t, envoyEntry("GET", "/orders/1", `"checkout-web"`))
		args := append(append([]string{}, c.args...), "--service", "orders", "--input", input)
		if out := b.usageRun(t, run{args: args, env: c.env}, false); out != "WARNING graphwake: usage not sent: "+c.want {
			t.Errorf("%v %v: out = %q", c.args, c.env, out)
		}
		if out := b.usageRun(t, run{args: append([]string{"query"}, c.args...), env: c.env}, false); out != "WARNING graphwake: "+c.want {
			t.Errorf("query %v %v: out = %q", c.args, c.env, out)
		}
		if b.usageGets != 0 || len(b.usagePosts) != 0 {
			t.Errorf("%v: %d gets, %d posts", c.args, b.usageGets, len(b.usagePosts))
		}
	}

	// With --source envoy, --mesh istio picks the Istio text of usage query; "ISTIO" and spaces are accepted.
	b := newBackend(t)
	out := b.usageRun(t, run{args: []string{"query", "--source", "envoy", "--mesh", " ISTIO "}}, true)
	if !strings.Contains(out, "mode: SERVER") || !strings.Contains(out, "%DOWNSTREAM_PEER_URI_SAN%") {
		t.Errorf("istio query =\n%s", out)
	}
	out = b.usageRun(t, run{args: []string{"query", "--source", "envoy"}}, true)
	if !strings.Contains(out, "json_format") || strings.Contains(out, "mode: SERVER") {
		t.Errorf("envoy query =\n%s", out)
	}
}
