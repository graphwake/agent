package usage

import (
	"net/netip"
	"strings"
	"testing"
)

// traefikLine is a line of Traefik's JSON access log (v3.6.25, the printed configuration) with the client address,
// the method, the host, the path and the members given as JSON text; "" leaves a member out, as Traefik does for a
// request without the kept header.
func traefikLine(client, method, host, path, clientID, username string) string {
	line := `{"ClientAddr":"` + client + `:28358","ClientHost":"` + client + `","ClientPort":"28358","ClientUsername":` + username +
		`,"DownstreamStatus":200,"RequestAddr":"` + host + `","RequestCount":7,"RequestHost":"` + host + `","RequestMethod":"` + method +
		`","RequestPath":"` + path + `","RequestPort":"-","RequestProtocol":"HTTP/1.1","RouterName":"api@file",` +
		`"StartUTC":"2026-12-01T09:12:26.641913178Z","entryPointName":"web","level":"info","msg":""`
	if clientID != "" {
		line += `,"request_X-Client-Id":` + clientID
	}
	return line + `,"time":"2026-12-01T09:12:26Z"}`
}

// traefikOne parses one line and returns its record; ok is false when the line was skipped.
func traefikOne(t *testing.T, line string, opts ParseOptions) (Record, bool) {
	t.Helper()
	got, skipped, err := parse(t, "traefik", line+"\n", opts)
	switch {
	case len(got) == 1 && skipped == 0 && err == nil:
		return got[0], true
	case len(got) == 0 && skipped == 1:
		return Record{}, false
	}
	t.Fatalf("records %d, skipped %d, err %v", len(got), skipped, err)
	return Record{}, false
}

func TestTraefik_KeptHeaderIsCaller(t *testing.T) {
	// Real Traefik v3.6.25 output of the printed configuration (addresses and service names replaced): the kept
	// X-Client-Id header is request_X-Client-Id, and a request without the header has no such member; the
	// query string is part of RequestPath; RequestHost keeps the letter case the caller sent, without the port.
	got := parseFixture(t, "traefik", "traefik-access.jsonl", ParseOptions{})
	addr := func(s string) netip.Addr { return netip.MustParseAddr(s) }
	want := []Record{
		{Caller: "checkout-web", Kind: "client", Method: "GET", Host: "api.example.com", Path: "/orders/8812", Count: 1, Day: "2026-12-01", ClientAddr: addr("192.0.2.10")},
		{Caller: "billing-batch", Kind: "client", Method: "POST", Host: "api.example.com", Path: "/orders", Count: 1, Day: "2026-12-01", ClientAddr: addr("192.0.2.10")},
		{Kind: "client", Method: "GET", Host: "api.example.com", Path: "/orders/8813", Count: 1, Day: "2026-12-01", ClientAddr: addr("198.51.100.7")},
		{Caller: "inventory-sync", Kind: "client", Method: "DELETE", Host: "api.example.com", Path: "/orders/8814", Count: 1, Day: "2026-12-01", ClientAddr: addr("192.0.2.11")},
		{Kind: "client", Method: "GET", Host: "api.example.com", Path: "/admin/reports", Count: 1, Day: "2026-12-01", ClientAddr: addr("203.0.113.5")},
		{Kind: "client", Method: "GET", Host: "api.example.com", Path: "/orders/8815", Count: 1, Day: "2026-12-01", ClientAddr: addr("198.51.100.7")},
	}
	assertRecords(t, got, want)

	for clientID, want := range map[string]string{
		`"checkout-web"`:   "checkout-web",
		`" checkout-web "`: "checkout-web",
		`"-"`:              "",
		`""`:               "",
		`null`:             "",
		"":                 "", // no member: the request had no X-Client-Id header
	} {
		r, ok := traefikOne(t, traefikLine("192.0.2.10", "get", "API.Example.com", "/orders/1?token="+marker+"#x", clientID, `"-"`), ParseOptions{})
		if !ok || r.Caller != want || r.Kind != "client" || r.Method != "GET" || r.Host != "api.example.com" || r.Path != "/orders/1" ||
			r.CallerKey != "" || strings.Contains(dump([]Record{r}), marker) {
			t.Errorf("X-Client-Id %s: record %+v, ok %v, want caller %q", clientID, r, ok, want)
		}
	}
	// The member is looked up ignoring case.
	line := strings.Replace(traefikLine("192.0.2.10", "GET", "api.example.com", "/orders/1", `"checkout-web"`, `"-"`), "request_X-Client-Id", "request_x-client-id", 1)
	if r, ok := traefikOne(t, line, ParseOptions{}); !ok || r.Caller != "checkout-web" {
		t.Errorf("lower-case member: record %+v, ok %v", r, ok)
	}
	// RequestCount is Traefik's running request number, never a count.
	if r, _ := traefikOne(t, traefikLine("192.0.2.10", "GET", "api.example.com", "/orders/1", "", `"-"`), ParseOptions{}); r.Count != 1 {
		t.Errorf("count %d, want 1", r.Count)
	}
	// A line that is not a request (no method, no path, a path that is no path, no time) is skipped and counted.
	for _, bad := range []string{
		traefikLine("192.0.2.10", "", "api.example.com", "/orders/1", "", `"-"`),
		traefikLine("192.0.2.10", "GET", "api.example.com", "orders", "", `"-"`),
		strings.Replace(traefikLine("192.0.2.10", "GET", "api.example.com", "/orders/1", "", `"-"`), `"StartUTC"`, `"StartLocalX"`, 1),
		`{"level":"info","msg":"Configuration loaded from file: /etc/traefik/traefik.yml","time":"2026-12-01T09:12:26Z"}`,
		`time="2026-12-01T09:12:26Z" level=info msg="Traefik version 3.6.25 built on 2026-07-31T12:26:11Z"`,
	} {
		if r, ok := traefikOne(t, bad, ParseOptions{}); ok {
			t.Errorf("line read: %+v\n%s", r, bad)
		}
	}
}

func TestTraefik_ClientUsernameOnlyByCallerField(t *testing.T) {
	line := traefikLine("203.0.113.5", "GET", "api.example.com", "/admin/reports", "", `"checkout-web"`)
	// By default the basic (or forward) auth user is not the caller, even when there is no X-Client-Id.
	if r, ok := traefikOne(t, line, ParseOptions{}); !ok || r.Caller != "" {
		t.Errorf("default: record %+v, ok %v", r, ok)
	}
	// --caller-field ClientUsername names it; Traefik's "-" for no user is no caller.
	opts := ParseOptions{CallerField: "ClientUsername"}
	if r, ok := traefikOne(t, line, opts); !ok || r.Caller != "checkout-web" || r.Kind != "client" {
		t.Errorf("--caller-field: record %+v, ok %v", r, ok)
	}
	if r, ok := traefikOne(t, traefikLine("203.0.113.5", "GET", "api.example.com", "/admin/reports", `"billing-batch"`, `"-"`), opts); !ok || r.Caller != "" {
		t.Errorf("--caller-field, no user: record %+v, ok %v", r, ok)
	}
	// The fixture's basic auth request, read with --caller-field.
	got := parseFixture(t, "traefik", "traefik-access.jsonl", opts)
	var callers []string
	for _, r := range got {
		callers = append(callers, r.Caller)
	}
	if strings.Join(callers, ",") != ",,,,checkout-web," {
		t.Errorf("callers %q", callers)
	}
}

func TestTraefik_ClientHostOnlyThroughMap(t *testing.T) {
	// ClientHost is only the record's map-only address; it is never the caller, and the raw address in ClientAddr
	// (with its port) is not read at all.
	for _, clientID := range []string{"", `"checkout-web"`} {
		r, ok := traefikOne(t, traefikLine("192.0.2.10", "GET", "api.example.com", "/orders/1", clientID, `"-"`), ParseOptions{})
		if !ok || r.ClientAddr != netip.MustParseAddr("192.0.2.10") || strings.Contains(r.Caller, "192.0.2.10") {
			t.Errorf("X-Client-Id %s: record %+v, ok %v", clientID, r, ok)
		}
	}
	// No address, or one that is not an address: no ClientAddr, and the line still counts.
	for _, host := range []string{"-", "", "not-an-address"} {
		r, ok := traefikOne(t, traefikLine(host, "GET", "api.example.com", "/orders/1", `"checkout-web"`, `"-"`), ParseOptions{})
		if !ok || r.ClientAddr.IsValid() || r.Caller != "checkout-web" {
			t.Errorf("ClientHost %q: record %+v, ok %v", host, r, ok)
		}
	}
	// IPv6, and an IPv4-mapped IPv6 address, which a CIDR row of IPv4 must still hold.
	for host, want := range map[string]string{"2001:db8::7": "2001:db8::7", "::ffff:192.0.2.10": "192.0.2.10"} {
		if r, ok := traefikOne(t, traefikLine(host, "GET", "api.example.com", "/orders/1", "", `"-"`), ParseOptions{}); !ok ||
			r.ClientAddr != netip.MustParseAddr(want) {
			t.Errorf("ClientHost %q: record %+v, ok %v", host, r, ok)
		}
	}

	// With a map: an exact row on the X-Client-Id value wins, then the longest prefix that holds the address; the
	// address alone names nobody.
	m, err := LoadCallerMap(strings.NewReader("match,name\ncheckout-web,checkout\n192.0.2.0/24,billing-batch\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		host, clientID, want string
		mapped               bool
	}{
		{"192.0.2.10", `"checkout-web"`, "checkout", true},        // the exact row beats the prefix
		{"192.0.2.10", "", "billing-batch", true},                 // no header: the prefix
		{"192.0.2.10", `"inventory-sync"`, "billing-batch", true}, // a header no exact row names: the prefix still wins
		{"198.51.100.7", "", "", false},                           // no row: no caller
		{"198.51.100.7", `"inventory-sync"`, "inventory-sync", false},
	} {
		r, _ := traefikOne(t, traefikLine(c.host, "GET", "api.example.com", "/orders/1", c.clientID, `"-"`), ParseOptions{})
		name, ok := m.KeyName(r.CallerKey)
		if !ok {
			name, ok = m.Name(r.Caller, r.ClientAddr)
		}
		if !ok {
			name = r.Caller
		}
		if name != c.want || ok != c.mapped {
			t.Errorf("%s %s: caller %q (mapped %v), want %q (%v)", c.host, c.clientID, name, ok, c.want, c.mapped)
		}
	}

	// --caller-field pointed at the address members: the address is the caller value, which the guard withholds
	// unless a row of the map names it.
	for _, field := range []string{"ClientHost", "ClientAddr"} {
		r, ok := traefikOne(t, traefikLine("192.0.2.10", "GET", "api.example.com", "/orders/1", `"checkout-web"`, `"-"`), ParseOptions{CallerField: field})
		if !ok || !LooksPersonal(r.Caller) {
			t.Errorf("--caller-field %s: record %+v, ok %v: the address is not withheld", field, r, ok)
		}
	}
}
