package usage

import (
	"encoding/json"
	"strings"
	"testing"
)

// apigatewayTemplates: one service, orders, whose spec names the stage in its server URL, as a spec exported from
// API Gateway does; it has a catch-all endpoint (GET /{}) and a one-segment files endpoint, which a greedy route
// would match if it were taken as a template.
func apigatewayTemplates(mappings ...Mapping) Templates {
	return Templates{Mappings: mappings, Services: []Service{{ID: "svc-orders", Name: "orders",
		ServerURLs: []string{"https://api.example.com/prod"}, Endpoints: []Endpoint{
			{ID: "ep-get", Method: "GET", Path: "/orders/{}"},
			{ID: "ep-list", Method: "POST", Path: "/orders"},
			{ID: "ep-line", Method: "PUT", Path: "/orders/{}/lines/{}"},
			{ID: "ep-patch", Method: "PATCH", Path: "/orders/{}"},
			{ID: "ep-any", Method: "GET", Path: "/{}"},
			{ID: "ep-root", Method: "GET", Path: "/"},
			{ID: "ep-files", Method: "GET", Path: "/files/{}"},
			{ID: "ep-del", Method: "DELETE", Path: "/{}"},
			{ID: "ep-post", Method: "POST", Path: "/{}"},
			{ID: "ep-nomethod", Path: "/"}, // a template without a method still never takes a record without one
		}}}}
}

// apigatewayPinned is apigatewayTemplates without server URLs: the pinned service decides, with no base path.
func apigatewayPinned() Templates {
	t := apigatewayTemplates()
	t.Services[0].ServerURLs = nil
	return t
}

// apigatewaySummary parses input with the apigateway preset and aggregates it against the templates, pinned to
// the orders service.
func apigatewaySummary(t *testing.T, input string, tpl Templates) (*Aggregator, Snapshot) {
	t.Helper()
	got, skipped, err := parse(t, "apigateway", input, ParseOptions{})
	if err != nil || skipped != 0 {
		t.Fatalf("skipped = %d, err = %v", skipped, err)
	}
	m, err := NewMatcher(tpl, "orders")
	if err != nil {
		t.Fatal(err)
	}
	agg := NewAggregator(m, false)
	for _, r := range got {
		agg.Add(r)
	}
	snap, err := agg.Snapshot("apigateway", "test")
	if err != nil {
		t.Fatal(err)
	}
	return agg, snap
}

func rowEndpoints(s Snapshot) map[string]string {
	eps := map[string]string{}
	for _, r := range s.Rows {
		eps[r.EndpointID] = r.Caller
	}
	return eps
}

func TestAPIGateway_RESTUsesResourcePathAsTemplate(t *testing.T) {
	assertRecords(t, parseFixture(t, "apigateway", "apigateway-rest.jsonl", ParseOptions{}), []Record{
		// The resource path is the template itself; the day is UTC.
		{Caller: "checkout-web", Kind: "client", Method: "GET", Host: "api.example.com", Path: "/orders/{orderId}", Count: 1, Day: "2026-11-18"},
		// "-" (an empty variable) is no caller; the API key id only feeds the caller map. 23:59:59 -0200 is the 18th in UTC.
		{Kind: "client", Method: "POST", Host: "api.example.com", Path: "/orders", Count: 1, Day: "2026-11-18", CallerKey: "EXAMPLEKEYID01"},
		// No API key: the client id is the map key.
		{Kind: "client", Method: "PUT", Host: "api.example.com", Path: "/orders/{orderId}/lines/{lineId}", Count: 1, Day: "2026-11-16", CallerKey: "exampleclientid0001"},
		// A greedy resource gives no template: no method and no path.
		{Caller: "billing-worker", Kind: "client", Host: "api.example.com", Count: 1, Day: "2026-11-15"},
	})

	// The template path matches the endpoint template segment by segment.
	_, snap := apigatewaySummary(t, `{"time":"18/Nov/2026:09:12:44 +0000","method":"GET","host":"api.example.com","route":"/orders/{orderId}","caller":"checkout-web"}
{"time":"18/Nov/2026:09:12:44 +0000","method":"PUT","host":"api.example.com","route":"/orders/{orderId}/lines/{lineId}","caller":"checkout-web"}`, apigatewayPinned())
	if eps := rowEndpoints(snap); len(eps) != 2 || eps["ep-get"] != "checkout-web" || eps["ep-line"] != "checkout-web" || snap.UnmatchedRequests != 0 {
		t.Fatalf("snapshot %+v", snap)
	}
}

func TestAPIGateway_HTTPRouteKeySplitsMethodAndPath(t *testing.T) {
	assertRecords(t, parseFixture(t, "apigateway", "apigateway-http.jsonl", ParseOptions{}), []Record{
		{Caller: "checkout-web", Kind: "client", Method: "GET", Host: "api.example.com", Path: "/orders/{orderId}", Count: 1, Day: "2026-11-18"},
		// An ANY route: the method is the request's.
		{Kind: "client", Method: "PATCH", Host: "api.example.com", Path: "/orders/{orderId}", Count: 1, Day: "2026-11-17", CallerKey: "exampleclientid0001"},
		// $default and ANY /{proxy+}: no template.
		{Caller: "billing-worker", Kind: "client", Host: "api.example.com", Count: 1, Day: "2026-11-16"},
		{Caller: "billing-worker", Kind: "client", Host: "api.example.com", Count: 1, Day: "2026-11-15"},
	})

	// Without a method member the route key's method is used; ANY alone gives no method, so the line is unreadable.
	got, skipped, err := parse(t, "apigateway", `{"time":"18/Nov/2026:09:12:44 +0000","host":"api.example.com","route":"DELETE /orders/{id}","caller":"a"}
{"time":"18/Nov/2026:09:12:44 +0000","method":"-","host":"api.example.com","route":"ANY /orders/{id}","caller":"a"}
{"time":"18/Nov/2026:09:12:44 +0000","method":"GET","host":"api.example.com","route":"GET orders","caller":"a"}
{"time":"2026-11-18T09:12:44Z","method":"GET","host":"api.example.com","route":"GET /orders","caller":"a"}`, ParseOptions{})
	if err != nil || skipped != 3 {
		t.Fatalf("skipped = %d, err = %v", skipped, err)
	}
	assertRecords(t, got, []Record{{Caller: "a", Kind: "client", Method: "DELETE", Host: "api.example.com", Path: "/orders/{id}", Count: 1, Day: "2026-11-18"}})
}

// Review Focus 2: a route that gives no template ($default, a greedy {proxy+} in REST or HTTP) is counted as
// unmatched, even where an endpoint such as GET /{} would accept its path, and nothing of it is sent.
func TestAPIGateway_DefaultRouteIsUnmatched(t *testing.T) {
	lines := []string{
		`{"time":"18/Nov/2026:09:12:44 +0000","method":"GET","host":"api.example.com","route":"$default","caller":"checkout-web"}`,
		`{"time":"18/Nov/2026:09:12:44 +0000","method":"GET","host":"api.example.com","route":"ANY /{proxy+}","caller":"checkout-web"}`,
		`{"time":"18/Nov/2026:09:12:44 +0000","method":"GET","host":"api.example.com","route":"GET /files/{proxy+}","caller":"checkout-web"}`,
		`{"time":"18/Nov/2026:09:12:44 +0000","method":"GET","host":"api.example.com","route":"/{proxy+}","caller":"checkout-web"}`,
		`{"time":"18/Nov/2026:09:12:44 +0000","method":"DELETE","host":"api.example.com","route":"/{path+}","caller":"checkout-web"}`,
	}
	noHost := apigatewayPinned()
	for _, tpl := range []Templates{noHost, apigatewayTemplates(Mapping{Host: "api.example.com", ServiceID: "svc-orders"})} {
		agg, snap := apigatewaySummary(t, strings.Join(lines, "\n"), tpl)
		if len(snap.Rows) != 0 || snap.UnmatchedRequests != 5 || snap.AnonymousRequests != 0 || snap.WithheldRequests != 0 {
			t.Fatalf("snapshot %+v", snap)
		}
		body, err := Encode(snap)
		if err != nil {
			t.Fatal(err)
		}
		for _, never := range []string{"proxy", "default", "files", "path+"} {
			if strings.Contains(string(body), never) {
				t.Errorf("%q in the body %s", never, body)
			}
		}
		// The local table shows the host and no part of the route.
		if u := agg.UnmatchedByPrefix(); len(u) != 1 || u[0].Host != "api.example.com" || u[0].Prefix != "/" || u[0].Count != 5 {
			t.Errorf("unmatched table %+v", u)
		}
	}

	// A named path variable in the same place is a template and matches.
	_, snap := apigatewaySummary(t, `{"time":"18/Nov/2026:09:12:44 +0000","method":"GET","host":"api.example.com","route":"GET /files/{name}","caller":"checkout-web"}`, noHost)
	if eps := rowEndpoints(snap); len(eps) != 1 || eps["ep-files"] == "" {
		t.Fatalf("snapshot %+v", snap)
	}
}

// API Gateway logs the resource path without the stage, while the spec's server URL may carry it (/prod): the host
// then finds no fitting base path. A source mapping on the host chooses the service, and its strip prefix removes a
// leading part of the template path (here a version resource the spec does not have).
func TestAPIGateway_StagePrefixStrippedBySourceMapping(t *testing.T) {
	in := `{"time":"18/Nov/2026:09:12:44 +0000","method":"GET","host":"api.example.com","route":"/orders/{orderId}","caller":"checkout-web"}
{"time":"18/Nov/2026:09:12:44 +0000","method":"GET","host":"api.example.com","route":"/v1/orders/{orderId}","caller":"checkout-web"}`

	// Without a mapping the host decides, and /prod is not a prefix of either path.
	_, snap := apigatewaySummary(t, in, apigatewayTemplates())
	if len(snap.Rows) != 0 || snap.UnmatchedRequests != 2 {
		t.Fatalf("without mapping: %+v", snap)
	}

	_, snap = apigatewaySummary(t, in, apigatewayTemplates(
		Mapping{Host: "api.example.com", ServiceID: "svc-orders"},
		Mapping{Host: "api.example.com", PathPrefix: "/v1", ServiceID: "svc-orders", StripPrefix: "/v1"},
	))
	if len(snap.Rows) != 1 || snap.Rows[0].EndpointID != "ep-get" || *snap.Rows[0].Count != 2 || snap.UnmatchedRequests != 0 {
		t.Fatalf("with mappings: %+v", snap)
	}
}

func TestAPIGateway_KeyIdMappedByCallerMap(t *testing.T) {
	// The map lookup itself is the CLI's (see internal/cli); here: the key reaches CallerKey only, and a map holds it.
	got, skipped, err := parse(t, "apigateway", `{"time":"18/Nov/2026:09:12:44 +0000","method":"GET","host":"api.example.com","route":"/orders/{id}","caller":"-","apiKeyId":" EXAMPLEKEYID01 ","clientId":"exampleclientid0001"}`, ParseOptions{})
	if err != nil || skipped != 0 || len(got) != 1 {
		t.Fatalf("records = %v, skipped = %d, err = %v", got, skipped, err)
	}
	if got[0].Caller != "" || got[0].CallerKey != "EXAMPLEKEYID01" {
		t.Fatalf("record %+v: the API key id wins over the client id and is never the caller", got[0])
	}
	m, err := LoadCallerMap(strings.NewReader("EXAMPLEKEYID01,partner-feed\n"))
	if err != nil {
		t.Fatal(err)
	}
	if name, ok := m.KeyName(got[0].CallerKey); !ok || name != "partner-feed" {
		t.Fatalf("KeyName = %q, %v", name, ok)
	}
}

func TestAPIGateway_QueryPrintsBothFormats(t *testing.T) {
	p, ok := PresetByName("apigateway")
	if !ok || p.DefaultKind != "client" || !strings.HasSuffix(p.Query, "\n") {
		t.Fatalf("preset %+v, %v", p, ok)
	}
	var formats []map[string]string
	for _, line := range strings.Split(p.Query, "\n") {
		if strings.HasPrefix(line, "{") {
			var f map[string]string
			if err := json.Unmarshal([]byte(line), &f); err != nil {
				t.Fatalf("format line %q: %v", line, err)
			}
			formats = append(formats, f)
		}
	}
	if len(formats) != 2 {
		t.Fatalf("%d format lines in\n%s", len(formats), p.Query)
	}
	rest, http := formats[0], formats[1]
	for _, f := range formats {
		if f["time"] != "$context.requestTime" || f["method"] != "$context.httpMethod" || f["host"] != "$context.domainName" ||
			f["clientId"] != "$context.authorizer.claims.client_id" || f["caller"] == "" {
			t.Errorf("format %v", f)
		}
	}
	if rest["route"] != "$context.resourcePath" || rest["caller"] != "$context.authorizer.principalId" || rest["apiKeyId"] != "$context.identity.apiKeyId" {
		t.Errorf("REST format %v", rest)
	}
	if http["route"] != "$context.routeKey" || http["apiKeyId"] != "" { // HTTP APIs have no API keys
		t.Errorf("HTTP format %v", http)
	}
	for _, want := range []string{"REST API", "HTTP API", "Lambda authorizer", "API key", "JWT", "--caller-map",
		"aws logs filter-log-events", "'events[].[message]'"} {
		if !strings.Contains(p.Query, want) {
			t.Errorf("query text lacks %q", want)
		}
	}
	// The IAM caller can carry a person's session name: never offered.
	if strings.Contains(p.Query, "identity.caller") || strings.Contains(p.Query, "identity.user") {
		t.Errorf("query offers the IAM caller:\n%s", p.Query)
	}

	// Both formats, filled in, are read back; so is the JSON answer of --output json --query 'events[].message'.
	filled := `{"time":"18/Nov/2026:09:12:44 +0000","method":"GET","host":"api.example.com","route":"/orders/{id}","caller":"checkout-web","apiKeyId":"-","clientId":"-"}`
	quoted, _ := json.Marshal(filled)
	got, skipped, err := parse(t, "apigateway", "[\n  "+string(quoted)+",\n  "+string(quoted)+"\n]\n", ParseOptions{})
	if err != nil || skipped != 0 || len(got) != 2 || got[0].Path != "/orders/{id}" || got[0].Caller != "checkout-web" {
		t.Fatalf("JSON answer: records = %v, skipped = %d, err = %v", got, skipped, err)
	}
}

func TestAPIGateway_CallerField(t *testing.T) {
	got, skipped, err := parse(t, "apigateway", `{"time":"18/Nov/2026:09:12:44 +0000","method":"GET","host":"api.example.com","route":"/orders/{id}","caller":"a","tenant":"partner-portal"}`,
		ParseOptions{CallerField: "tenant"})
	if err != nil || skipped != 0 || len(got) != 1 || got[0].Caller != "partner-portal" {
		t.Fatalf("records = %v, skipped = %d, err = %v", got, skipped, err)
	}
	// The key members are never a caller, whatever their case: the id stays a map key.
	for _, field := range []string{"apiKeyId", "APIKEYID", "clientId", " clientid"} {
		got, skipped, err := parse(t, "apigateway", `{"time":"18/Nov/2026:09:12:44 +0000","method":"GET","host":"api.example.com","route":"/orders/{id}","caller":"a","apiKeyId":"EXAMPLEKEYID01","clientId":"exampleclientid0001"}`,
			ParseOptions{CallerField: strings.TrimSpace(field)})
		if err != nil || skipped != 0 || len(got) != 1 || got[0].Caller != "" || got[0].CallerKey != "EXAMPLEKEYID01" {
			t.Errorf("--caller-field %q: records = %v, skipped = %d, err = %v", field, got, skipped, err)
		}
	}
}
