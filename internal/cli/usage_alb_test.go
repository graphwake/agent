package cli

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"strings"
	"testing"

	"github.com/graphwake/agent/internal/usage"
)

// albEntry is the AWS documentation's HTTP example access log entry (one line, scrubbed) with the client:port, the
// request and the user agent replaced.
func albEntry(client, request, userAgent string) string {
	return `http 2026-11-18T09:12:44.186641Z app/my-loadbalancer/50dc6c495c0c9188 ` + client + ` 198.51.100.1:80 ` +
		`0.000 0.001 0.000 200 200 34 366 "` + request + `" "` + userAgent + `" - - ` +
		`arn:aws:elasticloadbalancing:us-east-2:123456789012:targetgroup/my-targets/73e2d6bc24d8a067 ` +
		`"Root=1-58337262-36d228ad5d99923122bbe354" "-" "-" 0 2026-11-18T09:12:44.364000Z "forward" "-" "-" ` +
		`"198.51.100.1:80" "200" "-" "-" TID_1234abcd5678ef90 "-" "-" "-"` + "\n"
}

const albOrder = "GET https://api.example.com:443/orders/8812?token=abc HTTP/1.1"

func gz(t *testing.T, text string) string {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	if _, err := w.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func albRows(t *testing.T, b *backend) (usage.Snapshot, map[string]int64) {
	t.Helper()
	if len(b.usagePosts) != 1 {
		t.Fatalf("%d posts", len(b.usagePosts))
	}
	var snap usage.Snapshot
	if err := json.Unmarshal(b.usagePosts[0].Body, &snap); err != nil {
		t.Fatal(err)
	}
	rows := map[string]int64{}
	for _, r := range snap.Rows {
		rows[r.Caller] += *r.Count
	}
	return snap, rows
}

// The caller order of the AWS Application Load Balancer: a prefix row of the caller map that holds the client
// address, then the user agent's product (which an exact row may still rename), then unnamed.
func TestALB_CIDRMapBeatsUserAgent(t *testing.T) {
	input := albEntry("10.1.2.3:40000", albOrder, "checkout-service/2.4.1 (linux)") + // prefix hit beats the exact row
		albEntry("172.16.0.9:40000", albOrder, "checkout-service/2.4.1 (linux)") + // no prefix hit: the exact row
		albEntry("10.1.9.9:40000", albOrder, "Mozilla/5.0 (X11; Linux x86_64)") + // a browser in the mapped range
		albEntry("10.1.9.9:40000", albOrder, "okhttp/4.12.0") + // a generic library in the mapped range
		albEntry("172.16.0.9:40000", albOrder, "okhttp/4.12.0") + // a generic library elsewhere: unnamed
		albEntry("172.16.0.9:40000", albOrder, "inventory-sync/1.0") // no row at all: the product
	callerMap := "match,name\ncheckout-service,checkout-by-agent\n10.1.0.0/16,billing-batch\n"

	b := newBackend(t)
	b.usageRun(t, run{args: []string{"--source", "alb", "--service", "orders", "--input", writeInput(t, input),
		"--caller-map", writeCallerMap(t, callerMap)}}, false)
	snap, rows := albRows(t, b)
	want := map[string]int64{"billing-batch": 3, "checkout-by-agent": 1, "inventory-sync": 1}
	if len(rows) != len(want) || snap.AnonymousRequests != 1 || snap.Preset != "alb" {
		t.Fatalf("snapshot %+v", snap)
	}
	for caller, n := range want {
		if rows[caller] != n {
			t.Errorf("caller %q: %d requests, want %d (rows %v)", caller, rows[caller], n, rows)
		}
	}

	// Without a map: the product, without its version; browsers and generic libraries are unnamed.
	b = newBackend(t)
	b.usageRun(t, run{args: []string{"--source", "aws-alb", "--service", "orders", "--input", writeInput(t, input)}}, false)
	snap, rows = albRows(t, b)
	if len(rows) != 2 || rows["checkout-service"] != 2 || rows["inventory-sync"] != 1 || snap.AnonymousRequests != 3 {
		t.Fatalf("snapshot %+v", snap)
	}

	// No address, user agent, query string or map row is in the body or the dry run.
	dry := b.usageRun(t, run{args: []string{"--source", "elb", "--service", "orders", "--input", writeInput(t, input),
		"--caller-map", writeCallerMap(t, callerMap), "--dry-run"}}, true)
	for _, text := range []string{string(b.usagePosts[0].Body), dry} {
		for _, never := range []string{"10.1.", "172.16.", "198.51.100", "token", "abc", "Mozilla", "okhttp", "2.4.1", "linux", "10.1.0.0/16"} {
			if strings.Contains(text, never) {
				t.Errorf("%q leaked into %s", never, text)
			}
		}
	}
}

// A .gz access log file, as the load balancer writes it to S3, goes through the real CLI path; a cut one sends what
// was read and counts the rest as skipped; an empty gzip stream sends nothing.
func TestALB_GzipInputThroughCLI(t *testing.T) {
	plain := albEntry("192.0.2.10:2817", albOrder, "checkout-service/2.4.1") +
		albEntry("192.0.2.10:2817", "GET https://api.example.com:443/orders HTTP/1.1", "checkout-service/2.4.1") +
		albEntry("192.0.2.11:2817", albOrder, "curl/8.4.0")

	b := newBackend(t)
	b.usageRun(t, run{args: []string{"--source", "alb", "--service", "orders", "--input", writeInput(t, gz(t, plain))}}, false)
	snap, rows := albRows(t, b)
	if len(snap.Rows) != 2 || rows["checkout-service"] != 2 || snap.AnonymousRequests != 1 {
		t.Fatalf("snapshot %+v", snap)
	}

	// Cut in the gzip trailer: every line is read, and the dry run says one could not be.
	whole := gz(t, plain)
	dry := b.usageRun(t, run{args: []string{"--source", "alb", "--service", "orders", "--input", writeInput(t, whole[:len(whole)-4]),
		"--dry-run"}}, true)
	if !strings.Contains(dry, `"caller":"checkout-service"`) || !strings.Contains(dry, "1 line could not be read.") {
		t.Fatalf("dry run =\n%s", dry)
	}

	// An empty gzip stream: the file is not empty, but it holds no requests.
	b = newBackend(t)
	if out := b.usageRun(t, run{args: []string{"--source", "alb", "--service", "orders", "--input", writeInput(t, gz(t, ""))}}, false); out !=
		"WARNING graphwake: usage not sent: the input held no requests" {
		t.Fatalf("out = %q", out)
	}
	if len(b.usagePosts) != 0 {
		t.Fatalf("%d posts", len(b.usagePosts))
	}
}

// An exact caller-map row on a generic product, as the log writes it, names that product's requests outside every
// CIDR row; a CIDR row still wins inside its range; without a row the requests stay unnamed. Neither the row's
// match nor the product is ever in the body or the dry run.
func TestALB_ExactRowNamesGenericProduct(t *testing.T) {
	input := albEntry("172.16.0.9:40000", albOrder, "okhttp/4.12.0") + // outside every CIDR: the exact row
		albEntry("10.1.2.3:40000", albOrder, "okhttp/4.12.0") + // inside the CIDR: the CIDR row
		albEntry("172.16.0.9:40000", albOrder, "OkHttp/3.14.9") + // the row is "okhttp": letter case differs, unnamed
		albEntry("172.16.0.9:40000", albOrder, "curl/8.4.0") // no row: unnamed
	callerMap := "match,name\nokhttp,payments-android\n10.1.0.0/16,billing-batch\n"

	b := newBackend(t)
	b.usageRun(t, run{args: []string{"--source", "alb", "--service", "orders", "--input", writeInput(t, input),
		"--caller-map", writeCallerMap(t, callerMap)}}, false)
	snap, rows := albRows(t, b)
	if len(rows) != 2 || rows["payments-android"] != 1 || rows["billing-batch"] != 1 || snap.AnonymousRequests != 2 {
		t.Fatalf("snapshot %+v", snap)
	}
	dry := b.usageRun(t, run{args: []string{"--source", "alb", "--service", "orders", "--input", writeInput(t, input),
		"--caller-map", writeCallerMap(t, callerMap), "--dry-run"}}, true)
	for _, text := range []string{string(b.usagePosts[0].Body), dry} {
		for _, never := range []string{"okhttp", "OkHttp", "curl", "10.1.0.0/16"} {
			if strings.Contains(text, never) {
				t.Errorf("%q leaked into %s", never, text)
			}
		}
	}

	// Without a map every generic product stays unnamed and nothing is sent.
	b = newBackend(t)
	dry = b.usageRun(t, run{args: []string{"--source", "alb", "--service", "orders", "--input", writeInput(t, input), "--dry-run"}}, true)
	if !strings.Contains(dry, `"anonymousRequests":4`) || strings.Contains(dry, "okhttp") || strings.Contains(dry, "curl") {
		t.Fatalf("dry run =\n%s", dry)
	}
}
