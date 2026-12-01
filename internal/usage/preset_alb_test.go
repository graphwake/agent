package usage

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// albLine is the AWS documentation's HTTP example entry (one line, scrubbed) with the client:port, the request and
// the user agent fields replaced; every other field, and the trailing fields added since, stay as AWS shows them.
func albLine(client, request, userAgent string) string {
	return `http 2026-11-18T09:12:44.186641Z app/my-loadbalancer/50dc6c495c0c9188 ` + client + ` 198.51.100.1:80 ` +
		`0.000 0.001 0.000 200 200 34 366 "` + request + `" "` + userAgent + `" - - ` +
		`arn:aws:elasticloadbalancing:us-east-2:123456789012:targetgroup/my-targets/73e2d6bc24d8a067 ` +
		`"Root=1-58337262-36d228ad5d99923122bbe354" "-" "-" 0 2026-11-18T09:12:44.364000Z "forward" "-" "-" ` +
		`"198.51.100.1:80" "200" "-" "-" TID_1234abcd5678ef90 "-" "-" "-"`
}

const albGet = "GET https://api.example.com:443/orders/8812 HTTP/1.1"

// albOne parses one line and returns its record; ok is false when the line was skipped.
func albOne(t *testing.T, line string) (Record, bool) {
	t.Helper()
	got, skipped, err := parse(t, "alb", line+"\n", ParseOptions{})
	switch {
	case len(got) == 1 && skipped == 0 && err == nil:
		return got[0], true
	case len(got) == 0 && skipped == 1:
		return Record{}, false
	}
	t.Fatalf("records %d, skipped %d, err %v", len(got), skipped, err)
	return Record{}, false
}

func albCaller(t *testing.T, userAgent string) string {
	t.Helper()
	r, ok := albOne(t, albLine("192.0.2.10:2817", albGet, userAgent))
	if !ok {
		t.Fatalf("user agent %q: line skipped", userAgent)
	}
	return r.Caller
}

func TestALB_ParsesRequestAndDropsQuery(t *testing.T) {
	// The AWS documentation's example entries (HTTP, HTTPS, HTTP/2, WebSockets, secured WebSockets, Lambda
	// succeeded, Lambda failed), scrubbed, as the load balancer writes them to S3: gzip.
	got := parseFixture(t, "alb", "alb-access.log.gz", ParseOptions{})
	addr := func(s string) netip.Addr { return netip.MustParseAddr(s) }
	want := []Record{
		{Kind: "client", Method: "GET", Host: "www.example.com", Path: "/", Count: 1, Day: "2018-07-02", ClientAddr: addr("192.0.2.39"), CallerKey: "curl"},
		{Kind: "client", Method: "GET", Host: "www.example.com", Path: "/", Count: 1, Day: "2018-07-02", ClientAddr: addr("192.0.2.39"), CallerKey: "curl"},
		{Kind: "client", Method: "GET", Host: "198.51.100.105", Path: "/", Count: 1, Day: "2018-07-02", ClientAddr: addr("192.0.2.252"), CallerKey: "curl"},
		{Kind: "client", Method: "GET", Host: "198.51.100.30", Path: "/", Count: 1, Day: "2018-07-02", ClientAddr: addr("192.0.2.140")},
		{Kind: "client", Method: "GET", Host: "198.51.100.30", Path: "/", Count: 1, Day: "2018-07-02", ClientAddr: addr("192.0.2.140")},
		{Kind: "client", Method: "GET", Host: "www.example.com", Path: "/", Count: 1, Day: "2018-11-30", ClientAddr: addr("192.0.2.39"), CallerKey: "curl"},
		{Kind: "client", Method: "GET", Host: "www.example.com", Path: "/", Count: 1, Day: "2018-11-30", ClientAddr: addr("192.0.2.39"), CallerKey: "curl"},
	}
	assertRecords(t, got, want)

	// The query string goes first; the host is lower case and without its port; the method is upper case.
	r, ok := albOne(t, albLine("192.0.2.10:2817", "post HTTPS://API.Example.COM:443/orders/8812/lines?token="+marker+"#frag HTTP/1.1", "checkout-service/2.4.1"))
	if !ok {
		t.Fatal("line skipped")
	}
	if r.Method != "POST" || r.Host != "api.example.com" || r.Path != "/orders/8812/lines" || r.Day != "2026-11-18" || r.Count != 1 {
		t.Errorf("record %+v", r)
	}
	// A query string with a "/" or a space-free "?"-only URL.
	for request, path := range map[string]string{
		"GET http://api.example.com:80/orders?next=/x/y HTTP/1.1": "/orders",
		"GET http://api.example.com:80/?" + marker + " HTTP/1.1":  "/",
		"DELETE http://api.example.com/orders/1 HTTP/2.0":         "/orders/1",
	} {
		r, ok := albOne(t, albLine("192.0.2.10:2817", request, "checkout-service/2.4.1"))
		if !ok || r.Path != path || r.Host != "api.example.com" {
			t.Errorf("%q: record %+v, ok %v; want path %q", request, r, ok, path)
		}
	}

	// A request field that is no HTTP request is skipped, and nothing of it is kept: a client that sent no full
	// request ("- http://host:80- "), a lone "-", a URL without a path, a method that is not a token, no version.
	for _, request := range []string{
		"- http://api.example.com:80- ",
		"-",
		"",
		"GET http://api.example.com:80" + marker + " HTTP/1.1",
		"GET http://api.example.com:80?" + marker + " HTTP/1.1",
		"G{T http://api.example.com:80/" + marker + " HTTP/1.1",
		"GET http://api.example.com:80/" + marker,
		"GET /" + marker + " HTTP/1.1",
		"GET http:///" + marker + " HTTP/1.1",
		"GET http://api.example.com:80/" + marker + " SPDY/3",
		"GET http://api.example.com:80/a " + marker + " HTTP/1.1",
	} {
		if r, ok := albOne(t, albLine("192.0.2.10:2817", request, "checkout-service/2.4.1")); ok {
			t.Errorf("%q: read as %+v, want skipped", request, r)
		}
	}

	// Lines that are not ALB entries: an unknown type, too few fields, a bad time, a bad client:port, a quote inside
	// the request field.
	good := albLine("192.0.2.10:2817", albGet, "checkout-service/2.4.1")
	for name, line := range map[string]string{
		"unknown type":      "tcp" + strings.TrimPrefix(good, "http"),
		"classic ELB entry": `2026-11-18T09:12:44.186641Z my-loadbalancer 192.0.2.10:2817 198.51.100.1:80 0.000 0.001 0.000 200 200 0 29 "GET http://api.example.com:80/orders HTTP/1.1" "checkout-service/2.4.1" - -`,
		"cut after request": good[:strings.Index(good, `" "checkout`)+1],
		"bad time":          strings.Replace(good, "2026-11-18T09:12:44.186641Z", marker, 1),
		"quote in request":  albLine("192.0.2.10:2817", `GET http://api.example.com:80/orders?q="`+marker+`" HTTP/1.1`, "checkout-service/2.4.1"),
		"unquoted request":  strings.Replace(good, `"`+albGet+`"`, "GET", 1),
	} {
		if r, ok := albOne(t, line); ok {
			t.Errorf("%s: read as %+v, want skipped", name, r)
		}
	}

	// A line with fewer trailing fields (an older entry) or more (fields added later, a trailing "-") is read alike.
	short := good[:strings.Index(good, `" - - arn`)+1] // the 14 fields up to the user agent
	for name, line := range map[string]string{"older": short, "newer": good + ` 198.51.100.9 - - -`} {
		r, ok := albOne(t, line)
		if !ok || r.Path != "/orders/8812" || r.Caller != "checkout-service" {
			t.Errorf("%s: record %+v, ok %v", name, r, ok)
		}
	}
}

func TestALB_UserAgentProductWithoutVersion(t *testing.T) {
	for ua, want := range map[string]string{
		"checkout-service/2.4.1 (linux)":          "checkout-service",
		"checkout-service/2.4.1":                  "checkout-service",
		"checkout-service":                        "checkout-service",
		"Billing-Worker/7 okhttp/4.9.3":           "Billing-Worker",
		"inventory_sync/1.0 (+https://x.example)": "inventory_sync",
		"JavaService/1.0":                         "JavaService", // not the generic "Java"
		"curlish/1.0":                             "curlish",
		"aws-sdkx/1.0":                            "aws-sdkx", // only "aws-sdk-" is a prefix
		"grpcurl/1.8":                             "grpcurl",  // only "grpc-" is a prefix
		"Amazonia-sync/2":                         "Amazonia-sync",
	} {
		if r, _ := albOne(t, albLine("192.0.2.10:2817", albGet, ua)); r.Caller != want || r.CallerKey != "" {
			t.Errorf("user agent %q: caller %q, key %q; want %q, no key", ua, r.Caller, r.CallerKey, want)
		}
	}
	for ua, want := range map[string]string{
		"checkout-service/2.4.1 (linux)": "checkout-service",
		"a/b/c":                          "a",
		"-":                              "",
		"":                               "",
		" checkout":                      "",
		"(compatible)":                   "",
		"/1.0":                           "",
	} {
		got, ok := uaProduct(ua)
		if got != want || ok != (want != "") {
			t.Errorf("uaProduct(%q) = %q, %v; want %q", ua, got, ok, want)
		}
	}
}

func TestALB_BrowserIsUnnamed(t *testing.T) {
	for _, ua := range []string{
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36",
		"Mozilla/5.0 (iPhone; CPU iPhone OS 17_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.1 Mobile/15E148 Safari/604.1",
		"mozilla/4.0",
		"MOZILLA",
	} {
		if got := albCaller(t, ua); got != "" {
			t.Errorf("user agent %q: caller %q, want unnamed", ua, got)
		}
	}
}

func TestALB_GenericLibraryIsUnnamed(t *testing.T) {
	cases := map[string][]string{
		"okhttp":            {"okhttp/4.12.0", "OkHttp/3.14.9"},
		"python-requests":   {"python-requests/2.31.0"},
		"python-urllib3":    {"python-urllib3/2.1.0"},
		"aiohttp":           {"aiohttp/3.9.1", "AIOHTTP/3.8"},
		"Go-http-client":    {"Go-http-client/1.1", "Go-http-client/2.0"},
		"axios":             {"axios/1.6.2"},
		"node-fetch":        {"node-fetch/1.0 (+https://github.com/bitinn/node-fetch)", "node-fetch"},
		"undici":            {"undici"},
		"curl":              {"curl/8.4.0", "curl/7.46.0"},
		"Wget":              {"Wget/1.21.4", "wget/1.20"},
		"Java":              {"Java/17.0.9", "java/1.8.0_392"},
		"Apache-HttpClient": {"Apache-HttpClient/4.5.14 (Java/17.0.9)", "Apache-HttpClient/5.2.1 (Java/17)"},
		"ReactorNetty":      {"ReactorNetty/1.1.13"},
		"RestSharp":         {"RestSharp/110.2.0.0"},
		".NET":              {".NET/8.0"},
		"PostmanRuntime":    {"PostmanRuntime/7.36.0"},
		"aws-sdk-*":         {"aws-sdk-go/1.48.0 (go1.21.4; linux; amd64)", "aws-sdk-java/2.21.0 Linux/5.10", "aws-sdk-js/3.454.0", "AWS-SDK-RUST/1.0"},
		"Boto3":             {"Boto3/1.33.1 md/Botocore#1.33.1 ua/2.0 os/linux#5.10", "boto3/1.26.0"},
		"Botocore":          {"Botocore/1.33.1 ua/2.0", "botocore/1.29.0"},
		"Amazon":            {"Amazon CloudFront"},
		"Python-urllib":     {"Python-urllib/3.11"},
		"grpc-*":            {"grpc-go/1.59.0", "grpc-java-netty/1.60.0", "GRPC-node-js/1.9.0"},
		"Ruby":              {"Ruby"},
		"Faraday":           {"Faraday v2.7.11"},
		"GuzzleHttp":        {"GuzzleHttp/7"},
		"Dart":              {"Dart/3.1 (dart:io)"},
		"Dalvik":            {"Dalvik/2.1.0 (Linux; U; Android 14; Pixel 8 Build/UD1A.230803.041)"},
	}
	// Every entry of the list has a case, and no case is missing from the list.
	if len(cases) != len(genericUserAgents) {
		t.Fatalf("%d cases for %d list entries", len(cases), len(genericUserAgents))
	}
	for _, entry := range genericUserAgents {
		uas, ok := cases[entry]
		if !ok {
			t.Errorf("no case for list entry %q", entry)
		}
		for _, ua := range uas {
			// Unnamed, and the product, as the log writes it, is only the map-only key an exact row can name.
			r, ok := albOne(t, albLine("192.0.2.10:2817", albGet, ua))
			product, _ := uaProduct(ua)
			if !ok || r.Caller != "" || r.CallerKey != product || product == "" {
				t.Errorf("%s: user agent %q gives caller %q, key %q, ok %v; want unnamed, key %q", entry, ua, r.Caller, r.CallerKey, ok, product)
			}
		}
	}
}

func TestALB_DashUserAgentIsUnnamed(t *testing.T) {
	for _, ua := range []string{"-", "", " ", " -", `\"-\"`, "(compatible; x)", "/2.0", "  checkout-service/1.0"} {
		r, ok := albOne(t, albLine("192.0.2.10:2817", albGet, ua))
		if !ok {
			t.Errorf("user agent %q: line skipped, want read as unnamed", ua)
			continue
		}
		if r.Caller != "" {
			t.Errorf("user agent %q: caller %q, want unnamed", ua, r.Caller)
		}
	}
}

func TestALB_IPNeverSent(t *testing.T) {
	// The client address feeds only ClientAddr (the caller map's prefix rows); the caller never holds it, and a
	// product that is itself an address names no caller.
	for client, want := range map[string]string{
		"192.0.2.10:2817":       "192.0.2.10",
		"[2001:db8::7]:443":     "2001:db8::7",
		"[::ffff:192.0.2.9]:80": "192.0.2.9",
		// Not an address and a port: no ClientAddr, and the line is still read (the client field names no caller).
		"2001:db8::7:443":       "",
		"-":                     "",
		"::ffff:192.0.2.9:1234": "",
		marker:                  "",
	} {
		r, ok := albOne(t, albLine(client, albGet, "checkout-service/2.4.1"))
		if !ok {
			t.Errorf("client %q: line skipped", client)
			continue
		}
		var got string
		if r.ClientAddr.IsValid() {
			got = r.ClientAddr.String()
		}
		if got != want || r.Caller != "checkout-service" {
			t.Errorf("client %q: ClientAddr %q, caller %q; want %q, checkout-service", client, got, r.Caller, want)
		}
	}
	for _, ua := range []string{"192.0.2.10/1.0", "192.0.2.10", "2001:db8::7/1.0", "[2001:db8::7]"} {
		if got := albCaller(t, ua); got != "" {
			t.Errorf("user agent %q: caller %q, want unnamed", ua, got)
		}
	}

	// Through the summary: no client address of the fixture is in the body.
	got := parseFixture(t, "alb", "alb-access.log.gz", ParseOptions{})
	a := NewAggregator(mustMatcher(t, shop(), ""), false)
	for _, r := range got {
		r.Host, r.Path = "orders.internal", "/v1/orders/7"
		r.Caller = "checkout-service"
		a.Add(r)
	}
	s, err := a.Snapshot("alb", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	body, err := Encode(s)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Rows) != 1 || strings.Contains(string(body), "192.0.2") || strings.Contains(string(body), "198.51.100") {
		t.Errorf("body %s", body)
	}
}

func TestALB_TruncatedGzip(t *testing.T) {
	var first, second bytes.Buffer
	for i := 0; i < 50; i++ {
		fmt.Fprintln(&first, albLine("192.0.2.10:2817", fmt.Sprintf("GET https://api.example.com:443/orders/%d HTTP/1.1", i), "checkout-service/2.4.1"))
		fmt.Fprintln(&second, albLine(fmt.Sprintf("192.0.2.%d:%d", i, 40000+i*7919%9973), fmt.Sprintf("GET https://api.example.com:443/orders/%d HTTP/1.1", i*104729%99991), "billing/1.0"))
	}
	whole := gzipBytes(t, first.Bytes(), second.Bytes())
	// Cut in the middle of the second part: the 50 lines of the first part count, the rest is one skipped element,
	// and there is no error.
	firstEnd := len(gzipBytes(t, first.Bytes())) - 10 // without the final block and the trailer
	cut := whole[:firstEnd+(len(whole)-firstEnd)/2]
	got, skipped, err := parse(t, "alb", string(cut), ParseOptions{})
	if err != nil || skipped < 1 || len(got) < 50 || len(got) >= 100 {
		t.Fatalf("records %d, skipped %d, err %v", len(got), skipped, err)
	}
	for _, r := range got[:50] {
		if r.Caller != "checkout-service" {
			t.Fatalf("record %+v", r)
		}
	}
	// Only the gzip header: nothing read, one skipped, and the "nothing readable" error, not a read error.
	got, skipped, err = parse(t, "alb", string(whole[:12]), ParseOptions{})
	if len(got) != 0 || skipped != 1 || err == nil || strings.Contains(err.Error(), "reading the input") {
		t.Errorf("header only: records %d, skipped %d, err %v", len(got), skipped, err)
	}
	// The committed fixture cut in its trailer: every line read, the cut counted.
	data, err := os.ReadFile(filepath.Join("testdata", "alb-access.log.gz"))
	if err != nil {
		t.Fatal(err)
	}
	got, skipped, err = parse(t, "alb", string(data[:len(data)-4]), ParseOptions{})
	if err != nil || skipped != 1 || len(got) != 7 {
		t.Errorf("fixture cut in its trailer: records %d, skipped %d, err %v", len(got), skipped, err)
	}
}

// gunzipFixture returns the content of a .gz testdata file, else the file as it is.
func gunzipFixture(t *testing.T, file string, data []byte) []byte {
	t.Helper()
	if !strings.HasSuffix(file, ".gz") {
		return data
	}
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return plain
}
