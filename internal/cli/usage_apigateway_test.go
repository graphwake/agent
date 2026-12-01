package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/graphwake/agent/internal/usage"
)

// apigatewayInput is an Amazon API Gateway access log in the printed REST API format: two requests with an API key
// id, one with a Cognito client id, one with only a Lambda authorizer principal, and one with a key id the map does
// not hold. Every route is a template of the fake's orders service (GET /orders/{}, GET /orders).
const apigatewayInput = `{"time":"18/Nov/2026:09:12:44 +0000","method":"GET","host":"api.example.com","route":"/orders/{orderId}","caller":"-","apiKeyId":"EXAMPLEKEYID01","clientId":"-"}
{"time":"18/Nov/2026:10:00:00 +0000","method":"GET","host":"api.example.com","route":"/orders","caller":"-","apiKeyId":"EXAMPLEKEYID01","clientId":"-"}
{"time":"17/Nov/2026:09:00:00 +0000","method":"GET","host":"api.example.com","route":"/orders/{orderId}","caller":"-","apiKeyId":"-","clientId":"exampleclientid0001"}
{"time":"17/Nov/2026:09:00:00 +0000","method":"GET","host":"api.example.com","route":"/orders","caller":"billing-worker","apiKeyId":"-","clientId":"-"}
{"time":"16/Nov/2026:09:00:00 +0000","method":"GET","host":"api.example.com","route":"/orders","caller":"-","apiKeyId":"UNMAPPEDKEYID99","clientId":"-"}
`

const apigatewayMap = "match,name\nEXAMPLEKEYID01,partner-feed\nexampleclientid0001,mobile-app\n"

func apigatewayPost(t *testing.T, b *backend) usage.Snapshot {
	t.Helper()
	if len(b.usagePosts) != 1 {
		t.Fatalf("%d posts", len(b.usagePosts))
	}
	var snap usage.Snapshot
	if err := json.Unmarshal(b.usagePosts[0].Body, &snap); err != nil {
		t.Fatal(err)
	}
	return snap
}

// The key id and the client id name the caller through the map; with a key the map holds, the key's name wins
// over the principal.
func TestAPIGateway_KeyIdMappedByCallerMap(t *testing.T) {
	b := newBackend(t)
	b.usageRun(t, run{args: []string{"--source", "apigateway", "--service", "orders", "--input", writeInput(t, apigatewayInput),
		"--caller-map", writeCallerMap(t, apigatewayMap)}}, false)
	snap := apigatewayPost(t, b)
	rows := map[string]int64{}
	for _, r := range snap.Rows {
		rows[r.Caller+" "+r.EndpointID] = *r.Count
	}
	want := map[string]int64{"partner-feed ep-get": 1, "partner-feed ep-list": 1, "mobile-app ep-get": 1, "billing-worker ep-list": 1}
	if len(rows) != len(want) || snap.AnonymousRequests != 1 || snap.UnmatchedRequests != 0 || snap.Preset != "apigateway" {
		t.Fatalf("snapshot %+v", snap)
	}
	for k, n := range want {
		if rows[k] != n {
			t.Errorf("row %q = %d, want %d (rows %v)", k, rows[k], n, rows)
		}
	}

	// A key the map holds wins over the principal.
	b = newBackend(t)
	b.usageRun(t, run{args: []string{"--source", "api-gateway", "--service", "orders", "--caller-map", writeCallerMap(t, apigatewayMap),
		"--input", writeInput(t, `{"time":"18/Nov/2026:09:12:44 +0000","method":"GET","host":"api.example.com","route":"/orders","caller":"principal-name","apiKeyId":"EXAMPLEKEYID01"}`)}}, false)
	if snap := apigatewayPost(t, b); len(snap.Rows) != 1 || snap.Rows[0].Caller != "partner-feed" {
		t.Fatalf("snapshot %+v", snap)
	}
}

// Without a map hit a key id or client id gives no caller: the request is anonymous, and neither id is ever in the
// body or the dry-run output.
func TestAPIGateway_UnmappedKeyIdIsNotSent(t *testing.T) {
	b := newBackend(t)
	out := b.usageRun(t, run{args: []string{"--source", "apigw", "--service", "orders", "--input", writeInput(t, apigatewayInput)}}, false)
	snap := apigatewayPost(t, b)
	if len(snap.Rows) != 1 || snap.Rows[0].Caller != "billing-worker" || snap.AnonymousRequests != 4 {
		t.Fatalf("snapshot %+v", snap)
	}
	dry := b.usageRun(t, run{args: []string{"--source", "apigateway", "--service", "orders", "--input", writeInput(t, apigatewayInput),
		"--caller-map", writeCallerMap(t, apigatewayMap), "--dry-run"}}, true)
	for _, text := range []string{string(b.usagePosts[0].Body), out, dry} {
		for _, never := range []string{"EXAMPLEKEYID01", "exampleclientid0001", "UNMAPPEDKEYID99", "{orderId}"} {
			if strings.Contains(text, never) {
				t.Errorf("%q leaked into %s", never, text)
			}
		}
	}
	if !strings.Contains(dry, `"caller":"partner-feed"`) {
		t.Fatalf("dry run =\n%s", dry)
	}

	// --caller-field cannot turn a key member into the caller: every request is anonymous, so nothing is sent, and
	// the dry run shows no id either.
	for _, field := range []string{"apiKeyId", "CLIENTID"} {
		b := newBackend(t)
		out := b.usageRun(t, run{args: []string{"--source", "apigateway", "--service", "orders", "--caller-field", field,
			"--input", writeInput(t, apigatewayInput)}}, false)
		dry := b.usageRun(t, run{args: []string{"--source", "apigateway", "--service", "orders", "--caller-field", field,
			"--input", writeInput(t, apigatewayInput), "--dry-run"}}, true)
		if len(b.usagePosts) != 0 || !strings.Contains(dry, `"anonymousRequests":5`) {
			t.Fatalf("--caller-field %s: %d posts, dry run =\n%s", field, len(b.usagePosts), dry)
		}
		for _, text := range []string{out, dry} {
			for _, never := range []string{"EXAMPLEKEYID01", "exampleclientid0001", "UNMAPPEDKEYID99"} {
				if strings.Contains(text, never) {
					t.Errorf("--caller-field %s: %q leaked into %s", field, never, text)
				}
			}
		}
	}
}
