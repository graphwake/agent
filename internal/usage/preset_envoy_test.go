package usage

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

var istio = ParseOptions{Mesh: "istio"}

// envoyOne parses one line and returns its record; ok is false when the line was skipped.
func envoyOne(t *testing.T, line string, opts ParseOptions) (Record, bool) {
	t.Helper()
	got, skipped, err := parse(t, "envoy", line+"\n", opts)
	switch {
	case len(got) == 1 && skipped == 0 && err == nil:
		return got[0], true
	case len(got) == 0 && skipped == 1:
		return Record{}, false
	}
	t.Fatalf("records %d, skipped %d, err %v", len(got), skipped, err)
	return Record{}, false
}

func TestEnvoy_OriginalPathPreferredAndQueryDropped(t *testing.T) {
	// Real Envoy v1.39.6 output in the printed json_format; the third line went through a prefix_rewrite route
	// (/legacy/ to /), so Envoy logged X-ENVOY-ORIGINAL-PATH, the path the caller sent.
	got := parseFixture(t, "envoy", "envoy-json.jsonl", ParseOptions{})
	want := []Record{
		{Caller: "checkout-web", Kind: "service", Method: "GET", Host: "api.example.com", Path: "/orders/1", Count: 1, Day: "2026-12-01"},
		{Caller: "checkout-web", Kind: "service", Method: "POST", Host: "api.example.com", Path: "/orders", Count: 1, Day: "2026-12-01"},
		{Caller: "billing-batch", Kind: "service", Method: "GET", Host: "api.example.com", Path: "/legacy/orders/2", Count: 1, Day: "2026-12-01"},
		{Kind: "service", Method: "GET", Host: "api.example.com", Path: "/orders/3", Count: 1, Day: "2026-12-01"},
		{Caller: "inventory-sync", Kind: "service", Method: "DELETE", Host: "api.example.com", Path: "/orders/4", Count: 1, Day: "2026-12-01"},
		{Caller: "CN=checkout,O=Acme", Kind: "service", Method: "GET", Host: "orders.shop.svc.cluster.local", Path: "/orders/7", Count: 1, Day: "2026-12-01"},
		{Caller: "CN=billing-batch,OU=payments,O=Acme", Kind: "service", Method: "POST", Host: "orders.shop.svc.cluster.local", Path: "/orders", Count: 1, Day: "2026-12-01"},
		{Caller: "CN=Jane Doe,UID=jdoe,DC=example,DC=com", Kind: "service", Method: "GET", Host: "orders.shop.svc.cluster.local", Path: "/orders/8", Count: 1, Day: "2026-12-01"},
	}
	assertRecords(t, got, want)

	// The query string goes before matching: nothing of it is left in the record, in either mode.
	for _, c := range []struct {
		line string
		opts ParseOptions
	}{
		{`{"time":"2026-12-01T08:57:31.734Z","method":"GET","host":"api.example.com","path":"/orders/1?token=` + marker + `#x","caller":"checkout-web"}`, ParseOptions{}},
		{`{"start_time":"2026-12-01T08:57:31.734Z","method":"GET","authority":"api.example.com","path":"/orders/1?token=` + marker + `","upstream_cluster":"inbound|8080||","downstream_peer_uri_san":"spiffe://cluster.local/ns/shop/sa/checkout"}`, istio},
	} {
		r, ok := envoyOne(t, c.line, c.opts)
		if !ok || r.Path != "/orders/1" || strings.Contains(dump([]Record{r}), marker) {
			t.Errorf("mesh %q: record %+v, ok %v", c.opts.Mesh, r, ok)
		}
	}
	// A path that is no path (Envoy's "-" or null for a request it could not read) is skipped and counted.
	for _, path := range []string{`"-"`, `null`, `"orders"`} {
		if _, ok := envoyOne(t, `{"time":"2026-12-01T08:57:31.734Z","method":"GET","host":"api.example.com","path":`+path+`,"caller":"a"}`, ParseOptions{}); ok {
			t.Errorf("path %s: line read", path)
		}
	}
}

func TestEnvoy_HeaderCaller(t *testing.T) {
	line := func(caller string) string {
		return `{"time":"2026-12-01T08:57:31.734Z","method":"GET","host":"api.example.com","path":"/orders/1","caller":` + caller + `,"client":"billing-batch"}`
	}
	for caller, want := range map[string]string{
		`"checkout-web"`:   "checkout-web",
		`" checkout-web "`: "checkout-web",
		`null`:             "", // Envoy v1.39 writes null for a header the request does not have
		`"-"`:              "", // the documented mark for a missing value
		`""`:               "",
	} {
		r, ok := envoyOne(t, line(caller), ParseOptions{})
		if !ok || r.Caller != want || r.Kind != "service" || r.CallerKey != "" || r.ClientAddr.IsValid() {
			t.Errorf("caller %s: record %+v, ok %v, want caller %q", caller, r, ok, want)
		}
	}
	// --caller-field names another member of the line.
	if r, ok := envoyOne(t, line(`"checkout-web"`), ParseOptions{CallerField: "client"}); !ok || r.Caller != "billing-batch" {
		t.Errorf("caller field: %+v, %v", r, ok)
	}
	// Without a member the line still counts, with no caller name.
	if r, ok := envoyOne(t, `{"time":"2026-12-01T08:57:31.734Z","method":"GET","host":"api.example.com","path":"/orders/1"}`, ParseOptions{}); !ok || r.Caller != "" {
		t.Errorf("no caller member: %+v, %v", r, ok)
	}
}

// A certificate subject from %DOWNSTREAM_PEER_SUBJECT%, as Envoy writes it (RFC 2253 order), goes through the
// subject rules of every preset: its common name is sent, and a subject with a UID, DC, emailAddress or E part is
// withheld whole.
func TestEnvoy_SubjectCNRules(t *testing.T) {
	got := parseFixture(t, "envoy", "envoy-json.jsonl", ParseOptions{})
	tpl := Templates{Services: []Service{{ID: "s1", Name: "orders", Endpoints: []Endpoint{
		{ID: "e1", Method: "GET", Path: "/orders/{}"}, {ID: "e2", Method: "POST", Path: "/orders"}}}}}
	a := NewAggregator(mustMatcher(t, tpl, "orders"), false)
	for _, r := range got[5:] { // the three mutual TLS lines
		a.Add(r)
	}
	s, err := a.Snapshot("envoy", "test")
	if err != nil {
		t.Fatal(err)
	}
	callers := map[string]bool{}
	for _, row := range s.Rows {
		callers[row.Caller] = true
		if row.CallerKind != "service" {
			t.Errorf("row kind %q", row.CallerKind)
		}
	}
	if !reflect.DeepEqual(callers, map[string]bool{"checkout": true, "billing-batch": true}) || s.WithheldRequests != 1 {
		t.Errorf("callers %v, withheld %d", callers, s.WithheldRequests)
	}
}

func TestIstio_SpiffeToNamespaceSlashServiceAccount(t *testing.T) {
	// Envoy v1.39.6 output with the labels the Istio query prints (Istio's default JSON keys plus
	// downstream_peer_uri_san), inbound and outbound clusters named as Istio names them; see the task report.
	data, err := os.ReadFile(filepath.Join("testdata", "istio-json.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	got, res, err := parseResult(t, "envoy", string(data), istio)
	if err != nil || res.Skipped != 0 || res.Outbound != 1 {
		t.Fatalf("skipped %d, outbound %d, err %v", res.Skipped, res.Outbound, err)
	}
	want := []Record{
		{Caller: "shop/checkout", Kind: "service", Method: "GET", Host: "orders.shop.svc.cluster.local", Path: "/orders/9", Count: 1, Day: "2026-12-01"},
		{Caller: "shop/checkout", Kind: "service", Method: "PUT", Host: "orders.shop.svc.cluster.local", Path: "/orders/9", Count: 1, Day: "2026-12-01"},
		{Kind: "service", Method: "GET", Host: "orders.shop.svc.cluster.local", Path: "/orders/10", Count: 1, Day: "2026-12-01"},
	}
	assertRecords(t, got, want)

	for uri, want := range map[string]string{
		"spiffe://cluster.local/ns/shop/sa/checkout":          "shop/checkout",
		"spiffe://prod.acme.example/ns/billing/sa/batch.v2":   "billing/batch.v2",
		"spiffe://td/ns/default/sa/default":                   "default/default",
		"spiffe://cluster.local/ns/a-1/sa/sa-2":               "a-1/sa-2",
		" spiffe://cluster.local/ns/shop/sa/checkout ":        "shop/checkout",
		"spiffe://cluster.local/ns/shop/sa/checkout/extra":    "",
		"spiffe://cluster.local/ns/shop/sa/":                  "",
		"spiffe://cluster.local/ns//sa/checkout":              "",
		"spiffe:///ns/shop/sa/checkout":                       "",
		"spiffe://cluster.local/sa/checkout/ns/shop":          "",
		"spiffe://cluster.local/ns/Shop/sa/checkout":          "",
		"spiffe://cluster.local/ns/shop/sa/check out":         "",
		"spiffe://cluster.local/ns/shop/sa/checkout?x=1":      "",
		"spiffe://cluster.local/ns/shop/sa/checkout#x":        "",
		"spiffe://user@cluster.local/ns/shop/sa/checkout":     "",
		"spiffe://cluster.local:8080/ns/shop/sa/checkout":     "",
		"SPIFFE://cluster.local/ns/shop/sa/checkout":          "",
		"https://cluster.local/ns/shop/sa/checkout":           "",
		"spiffe://a/ns/shop/sa/checkout,spiffe://b/ns/x/sa/y": "", // two URI SANs
		"shop/checkout": "",
	} {
		if got, ok := spiffeName(strings.TrimSpace(uri)); got != want || ok != (want != "") {
			t.Errorf("spiffeName(%q) = %q, %v, want %q", uri, got, ok, want)
		}
	}
}

func TestIstio_EmptySANIsUnnamed(t *testing.T) {
	line := func(san string) string {
		return `{"start_time":"2026-12-01T09:01:13.941Z","method":"GET","authority":"orders.shop.svc.cluster.local","path":"/orders/9","upstream_cluster":"inbound|8080||","downstream_peer_uri_san":` + san + `}`
	}
	// Without mutual TLS the sidecar has no peer certificate: Envoy writes null (or "-"); a value that is not a
	// workload's SPIFFE id names no caller either, and the raw URI is never the caller.
	for _, san := range []string{`null`, `"-"`, `""`, `"spiffe://cluster.local/ns/shop"`, `"spiffe://cluster.local/ns/shop/sa/checkout,spiffe://cluster.local/ns/x/sa/y"`, `"https://checkout.example"`} {
		r, ok := envoyOne(t, line(san), istio)
		if !ok || r.Caller != "" || r.CallerKey != "" {
			t.Errorf("san %s: record %+v, ok %v", san, r, ok)
		}
	}
	// A line without the member is not a line of the Graphwake provider (Istio's own default JSON log, written next
	// to it): it is skipped and counted, never a request, whatever --caller-field names.
	noMember := strings.Replace(line(`null`), `,"downstream_peer_uri_san":null`, "", 1)
	if _, ok := envoyOne(t, noMember, istio); ok {
		t.Errorf("no SAN member: line read")
	}
	if r, ok := envoyOne(t, noMember, ParseOptions{Mesh: "istio", CallerField: "path"}); ok {
		t.Errorf("no SAN member with --caller-field: line read: %+v", r)
	}
	// Plain Envoy (no --mesh) never needs the member, with or without --caller-field.
	plain := `{"time":"2026-12-01T09:01:13.941Z","method":"GET","host":"h","path":"/orders/9","client":"billing-batch"}`
	if r, ok := envoyOne(t, plain, ParseOptions{CallerField: "client"}); !ok || r.Caller != "billing-batch" {
		t.Errorf("plain with --caller-field: %+v, %v", r, ok)
	}
}

// Istio's default JSON access log and the Graphwake provider can both be on: the same call is then logged twice, once
// in each format. Only the Graphwake line counts, so the call is one request.
func TestIstio_DefaultFormatLineNotCounted(t *testing.T) {
	// Istio's default JSON keys (istio.io "Envoy Access Logs"), as the inbound sidecar writes them.
	def := `{"start_time":"2026-12-01T09:01:13.941Z","method":"GET","path":"/orders/9","protocol":"HTTP/1.1","response_code":200,` +
		`"response_flags":"-","bytes_received":0,"bytes_sent":2,"duration":1,"authority":"orders.shop.svc.cluster.local:8080",` +
		`"upstream_cluster":"inbound|8080||","downstream_remote_address":"192.0.2.10:40000","route_name":"default"}`
	gw := `{"authority":"orders.shop.svc.cluster.local:8080","downstream_peer_uri_san":"spiffe://cluster.local/ns/shop/sa/checkout",` +
		`"method":"GET","path":"/orders/9","start_time":"2026-12-01T09:01:13.941Z","upstream_cluster":"inbound|8080||"}`
	got, res, err := parseResult(t, "envoy", def+"\n"+gw+"\n", istio)
	if err != nil || len(got) != 1 || got[0].Caller != "shop/checkout" || res.Skipped != 1 || res.Outbound != 0 {
		t.Errorf("records %s, skipped %d, outbound %d, err %v", dump(got), res.Skipped, res.Outbound, err)
	}
}

func TestIstio_TrustDomainNeverSent(t *testing.T) {
	// Only <namespace>/<service account> is ever the caller: the trust domain and the scheme are not in any record.
	in := `{"start_time":"2026-12-01T09:01:13.941Z","method":"GET","authority":"orders.shop.svc.cluster.local","path":"/orders/9","upstream_cluster":"inbound|8080||","downstream_peer_uri_san":"spiffe://acme-prod.example/ns/shop/sa/checkout"}` + "\n" +
		`{"start_time":"2026-12-01T09:01:13.941Z","method":"GET","authority":"orders.shop.svc.cluster.local","path":"/orders/9","upstream_cluster":"inbound|8080||","downstream_peer_uri_san":"spiffe://acme-prod.example/ns/shop/sa/checkout/x"}` + "\n"
	got, _, err := parse(t, "envoy", in, istio)
	if err != nil || len(got) != 2 {
		t.Fatalf("%d records, err %v", len(got), err)
	}
	if got[0].Caller != "shop/checkout" || got[1].Caller != "" {
		t.Errorf("records %s", dump(got))
	}
	if d := dump(got); strings.Contains(d, "acme-prod") || strings.Contains(d, "spiffe") {
		t.Errorf("trust domain in records: %s", d)
	}
	// --caller-field in Istio mode: a SPIFFE id in the named member is reduced in the same way; another value is
	// kept as it is (the guard still applies later).
	line := `{"start_time":"2026-12-01T09:01:13.941Z","method":"GET","authority":"orders.shop.svc.cluster.local","path":"/orders/9","upstream_cluster":"inbound|8080||","downstream_peer_uri_san":null,"peer":"spiffe://acme-prod.example/ns/shop/sa/checkout","client":"billing-batch"}`
	if r, ok := envoyOne(t, line, ParseOptions{Mesh: "istio", CallerField: "peer"}); !ok || r.Caller != "shop/checkout" {
		t.Errorf("caller field peer: %+v, %v", r, ok)
	}
	if r, ok := envoyOne(t, line, ParseOptions{Mesh: "istio", CallerField: "client"}); !ok || r.Caller != "billing-batch" {
		t.Errorf("caller field client: %+v, %v", r, ok)
	}
}

// Istio: only the inbound sidecar's lines count, so a call logged by both sidecars counts once. A line whose
// upstream cluster is outbound is left out and counted apart, never as a line that could not be read.
func TestIstio_OutboundLinesLeftOut(t *testing.T) {
	line := func(cluster string) string {
		return `{"start_time":"2026-12-01T09:01:13.941Z","method":"GET","authority":"orders.shop.svc.cluster.local","path":"/orders/9","upstream_cluster":` + cluster + `,"downstream_peer_uri_san":"spiffe://cluster.local/ns/shop/sa/checkout"}` + "\n"
	}
	in := line(`"inbound|8080||"`) + line(`"outbound|8080||orders.shop.svc.cluster.local"`) + line(`"PassthroughCluster"`) +
		line(`"BlackHoleCluster"`) + line(`"InboundPassthroughCluster"`) + line(`null`)
	got, res, err := parseResult(t, "envoy", in, istio)
	if err != nil || len(got) != 3 || res.Outbound != 3 || res.Skipped != 0 {
		t.Errorf("records %d, outbound %d, skipped %d, err %v", len(got), res.Outbound, res.Skipped, err)
	}
	// Only outbound lines: no error, nothing read, all of them counted as outbound.
	got, res, err = parseResult(t, "envoy", line(`"outbound|8080||orders.shop.svc.cluster.local"`), istio)
	if err != nil || len(got) != 0 || res.Outbound != 1 || res.Skipped != 0 {
		t.Errorf("only outbound: records %d, outbound %d, skipped %d, err %v", len(got), res.Outbound, res.Skipped, err)
	}
	// Without --mesh istio the direction is not looked at (plain Envoy logs have no upstream_cluster member).
	plain := `{"time":"2026-12-01T09:01:13.941Z","method":"GET","host":"h","path":"/orders/9","upstream_cluster":"outbound|8080||x","caller":"a"}` + "\n"
	if got, res, err := parseResult(t, "envoy", plain, ParseOptions{}); err != nil || len(got) != 1 || res.Outbound != 0 {
		t.Errorf("plain: records %d, outbound %d, err %v", len(got), res.Outbound, err)
	}
}

func TestIstio_GzipInput(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "istio-json.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	plain, _, _ := parseResult(t, "envoy", string(data), istio)
	got, res, err := parseResult(t, "envoy", string(gzipBytes(t, data)), istio)
	if err != nil || res.Skipped != 0 || res.Outbound != 1 || !reflect.DeepEqual(got, plain) {
		t.Errorf("gzip: records %s, outbound %d, skipped %d, err %v", dump(got), res.Outbound, res.Skipped, err)
	}
}

func TestEnvoy_MeshQueries(t *testing.T) {
	p, _ := PresetByName("envoy")
	if _, ok := p.MeshQueries["istio"]; !ok || len(p.MeshQueries) != 1 {
		t.Fatalf("mesh queries %v", p.MeshQueries)
	}
	for _, want := range []string{"%REQ(X-ENVOY-ORIGINAL-PATH?:PATH)%", "%START_TIME%", "%REQ(:AUTHORITY)%", "%REQ(:METHOD)%", "json_format", "%DOWNSTREAM_PEER_SUBJECT%"} {
		if !strings.Contains(p.Query, want) {
			t.Errorf("envoy query lacks %s", want)
		}
	}
	for _, want := range []string{"downstream_peer_uri_san: \"%DOWNSTREAM_PEER_URI_SAN%\"", "upstream_cluster: \"%UPSTREAM_CLUSTER_RAW%\"", "mode: SERVER", "envoyFileAccessLog", "kind: Telemetry",
		"kubectl logs -n <namespace> -l app=<app> -c istio-proxy --since=168h --tail=-1", "--max-log-requests", "omitEmptyValues", "existing mesh-wide Telemetry resource"} {
		if !strings.Contains(p.MeshQueries["istio"], want) {
			t.Errorf("istio query lacks %s", want)
		}
	}
	for _, name := range PresetNames() {
		if q, _ := PresetByName(name); name != "envoy" && q.MeshQueries != nil {
			t.Errorf("%s has mesh queries", name)
		}
	}
}
