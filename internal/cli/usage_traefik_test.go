package cli

import (
	"os"
	"strings"
	"testing"
)

// The real Traefik fixture through the CLI: the kept X-Client-Id header names the caller, a prefix row of the caller
// map names a request by its client address, and no address, query string or map row is in the body or the dry run.
func TestTraefik_FixtureThroughCLI(t *testing.T) {
	data, err := os.ReadFile("../usage/testdata/traefik-access.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	input := writeInput(t, string(data))
	callerMap := "match,name\n198.51.100.0/24,partner-portal\n"

	b := newBackend(t)
	b.usageRun(t, run{args: []string{"--source", "traefik", "--service", "orders", "--input", input}}, false)
	snap, rows := albRows(t, b)
	// The endpoint list has GET /orders and GET /orders/{}: the POST and DELETE lines match nothing.
	if len(rows) != 1 || rows["checkout-web"] != 1 || snap.UnmatchedRequests != 2 || snap.Preset != "traefik" ||
		snap.Rows[0].CallerKind != "client" {
		t.Fatalf("snapshot %+v", snap)
	}

	b = newBackend(t)
	b.usageRun(t, run{args: []string{"--source", "traefik", "--service", "orders", "--input", input,
		"--caller-map", writeCallerMap(t, callerMap)}}, false)
	_, mapped := albRows(t, b)
	if len(mapped) != 2 || mapped["partner-portal"] != 2 || mapped["checkout-web"] != 1 {
		t.Fatalf("rows %v", mapped)
	}

	// A prefix row never renames a request whose X-Client-Id named a caller (lines 1 and 2: checkout-web and
	// billing-batch from 192.0.2.10); an exact row on the header value does.
	b = newBackend(t)
	b.usageRun(t, run{args: []string{"--source", "traefik", "--service", "orders", "--input", input,
		"--caller-map", writeCallerMap(t, "192.0.2.0/24,edge-clients\n")}}, false)
	if _, rows := albRows(t, b); len(rows) != 1 || rows["checkout-web"] != 1 {
		t.Fatalf("prefix over header: rows %v", rows)
	}
	b = newBackend(t)
	b.usageRun(t, run{args: []string{"--source", "traefik", "--service", "orders", "--input", input,
		"--caller-map", writeCallerMap(t, "192.0.2.0/24,edge-clients\ncheckout-web,checkout\n")}}, false)
	if _, rows := albRows(t, b); len(rows) != 1 || rows["checkout"] != 1 {
		t.Fatalf("exact row over prefix: rows %v", rows)
	}

	dry := b.usageRun(t, run{args: []string{"--source", "traefik", "--service", "orders", "--input", input,
		"--caller-map", writeCallerMap(t, callerMap), "--dry-run"}}, true)
	if !strings.Contains(dry, "Mapped by caller map: 2") {
		t.Fatalf("dry run =\n%s", dry)
	}
	for _, text := range []string{string(b.usagePosts[0].Body), dry} {
		for _, never := range []string{"192.0.2.", "198.51.100.", "203.0.113.", "token", "expand", "28358", "/24"} {
			if strings.Contains(text, never) {
				t.Errorf("%q leaked into %s", never, text)
			}
		}
	}
}

func TestTraefik_QueryPrintsStaticConfig(t *testing.T) {
	b := newBackend(t)
	out := b.usageRun(t, run{args: []string{"query", "--source", "Traefik"}}, true)
	for _, want := range []string{"format: json", "X-Client-Id: keep", "--accesslog.fields.headers.names.X-Client-Id=keep",
		"--caller-field ClientUsername", "--caller-map", "graphwake usage --source traefik --input"} {
		if !strings.Contains(out, want) {
			t.Errorf("query lacks %q:\n%s", want, out)
		}
	}
	if b.usageGets != 0 || len(b.usagePosts) != 0 {
		t.Fatalf("network calls: %d gets, %d posts", b.usageGets, len(b.usagePosts))
	}
}
