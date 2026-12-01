package usage

import (
	"net/netip"
	"strings"
	"testing"
)

func mustCallerMap(t *testing.T, text string) *CallerMap {
	t.Helper()
	m, err := LoadCallerMap(strings.NewReader(text))
	if err != nil {
		t.Fatalf("LoadCallerMap: %v", err)
	}
	return m
}

func TestCallerMap_ExactBeatsCIDR(t *testing.T) {
	m := mustCallerMap(t, "match,name\n10.0.0.0/8,internal-batch\nokhttp/4.9.3,android-app\n10.1.2.3,ops-box\nAKIAEXAMPLE,partner-feed\n")
	for _, c := range []struct {
		value, addr, want string
		ok                bool
	}{
		{"okhttp/4.9.3", "10.1.2.3", "android-app", true},      // the exact value wins over the address's prefixes
		{"AKIAEXAMPLE", "", "partner-feed", true},              // exact, no address
		{"  AKIAEXAMPLE ", "", "partner-feed", true},           // surrounding space is not part of the value
		{"unknown", "10.1.2.3", "ops-box", true},               // a bare address is a one-address prefix
		{"unknown", "10.9.9.9", "internal-batch", true},        // the prefix
		{"10.9.9.9", "", "internal-batch", true},               // an address as the value, with no address given
		{"unknown", "::ffff:10.9.9.9", "internal-batch", true}, // an IPv4-mapped IPv6 address
		{"unknown", "192.168.0.1", "", false},
		{"akiaexample", "", "", false}, // exact is exact: case counts
		{"", "", "", false},
	} {
		var addr netip.Addr
		if c.addr != "" {
			addr = netip.MustParseAddr(c.addr)
		}
		got, ok := m.Name(c.value, addr)
		if got != c.want || ok != c.ok {
			t.Errorf("Name(%q, %q) = %q, %v; want %q, %v", c.value, c.addr, got, ok, c.want, c.ok)
		}
	}
	// A nil map names nothing, so the caller needs no branch.
	var none *CallerMap
	if got, ok := none.Name("AKIAEXAMPLE", netip.MustParseAddr("10.1.2.3")); ok || got != "" {
		t.Errorf("nil map named %q", got)
	}
	if got, ok := none.KeyName("AKIAEXAMPLE"); ok || got != "" {
		t.Errorf("nil map named key %q", got)
	}
}

func TestCallerMap_LongestCIDRWins(t *testing.T) {
	m := mustCallerMap(t, "10.0.0.0/8,wide\n10.2.0.0/16,team-b\n10.2.3.0/24,team-b-batch\n10.4.5.6/16,team-d\n2001:db8::/32,v6-wide\n2001:db8:1::/48,v6-narrow\n")
	for addr, want := range map[string]string{
		"10.2.3.4":        "team-b-batch",
		"10.2.4.4":        "team-b",
		"10.4.9.9":        "team-d", // "10.4.5.6/16" is read as 10.4.0.0/16
		"10.3.0.1":        "wide",
		"2001:db8:1::5":   "v6-narrow",
		"2001:db8:2::5":   "v6-wide",
		"172.16.0.1":      "",
		"2001:db9:1::5":   "",
		"::ffff:10.2.3.4": "team-b-batch",
	} {
		got, _ := m.Name("", netip.MustParseAddr(addr))
		if got != want {
			t.Errorf("%s: got %q, want %q", addr, got, want)
		}
	}
}

func TestCallerMap_CallerKeyExactOnly(t *testing.T) {
	m := mustCallerMap(t, "10.0.0.0/8,internal-batch\n10.1.2.3,ops-box\n5f2kq81abc,partner-feed\n")
	if got, ok := m.KeyName("5f2kq81abc"); !ok || got != "partner-feed" {
		t.Errorf("KeyName(exact) = %q, %v", got, ok)
	}
	// A key is tried against the exact rows only: a prefix row, even a one-address one, never matches it.
	for _, key := range []string{"10.1.2.3", "10.9.9.9", "", "5F2KQ81ABC"} {
		if got, ok := m.KeyName(key); ok {
			t.Errorf("KeyName(%q) = %q, want no match", key, got)
		}
	}
}

func TestCallerMap_BadRowStopsWithRowNumberOnly(t *testing.T) {
	for name, c := range map[string]struct {
		text string
		row  string
	}{
		"bad CIDR":            {"match,name\nokhttp,android\n10.0.0.0/33,secret-team-x\n", "row 3"},
		"bad IPv6 CIDR":       {"2001:db8::/200,secret-team-x\n", "row 1"},
		"empty name":          {"okhttp,android\n\nAKIASECRETVALUE,\n", "row 3"},
		"empty match":         {"okhttp,android\n , secret-team-x\n", "row 2"},
		"one column":          {"AKIASECRETVALUE\n", "row 1"},
		"three columns":       {"okhttp,android\nAKIASECRETVALUE,secret-team-x,extra\n", "row 2"},
		"broken quote":        {"\"AKIASECRETVALUE,secret-team-x\n", "row 1"},
		"repeated match":      {"AKIASECRETVALUE,a\nAKIASECRETVALUE,secret-team-x\n", "row 2"},
		"header not first":    {"okhttp,android\nmatch,name\n", "row 2"},
		"repeated prefix":     {"10.0.0.0/8,a\n10.1.0.0/8,secret-team-x\n", "row 2"},
		"address with suffix": {"10.0.0.1/abc,secret-team-x\n", "row 1"},
	} {
		_, err := LoadCallerMap(strings.NewReader(c.text))
		if err == nil {
			t.Errorf("%s: no error", name)
			continue
		}
		msg := err.Error()
		if !strings.HasPrefix(msg, "caller map "+c.row+": ") {
			t.Errorf("%s: %q does not name %s", name, msg, c.row)
		}
		for _, secret := range []string{"AKIASECRETVALUE", "secret-team-x", "10.0.0.0", "2001:db8", "okhttp", "android", "/33", "/200", "abc"} {
			if strings.Contains(msg, secret) {
				t.Errorf("%s: %q repeats the row's content (%s)", name, msg, secret)
			}
		}
	}

	// A header line, blank lines, a byte order mark and CRLF line ends are fine; an empty file is an empty map.
	m := mustCallerMap(t, "\xef\xbb\xbfMatch , Name\r\n\r\nokhttp,android\r\n\"a,b\",quoted\r\n")
	if got, _ := m.Name("okhttp", netip.Addr{}); got != "android" {
		t.Errorf("okhttp: %q", got)
	}
	if got, _ := m.Name("a,b", netip.Addr{}); got != "quoted" {
		t.Errorf("quoted match: %q", got)
	}
	if got, _ := mustCallerMap(t, "").Name("okhttp", netip.Addr{}); got != "" {
		t.Errorf("empty map named %q", got)
	}
}

// A key is trimmed like a caller value is: the same row names " k " and "k".
func TestCallerMap_KeyNameTrimsLikeName(t *testing.T) {
	m := mustCallerMap(t, "5f2kq81abc,partner-feed\n")
	for _, key := range []string{"5f2kq81abc", " 5f2kq81abc", "5f2kq81abc\t", "  5f2kq81abc  "} {
		if got, ok := m.KeyName(key); !ok || got != "partner-feed" {
			t.Errorf("KeyName(%q) = %q, %v", key, got, ok)
		}
		if got, ok := m.Name(key, netip.Addr{}); !ok || got != "partner-feed" {
			t.Errorf("Name(%q) = %q, %v", key, got, ok)
		}
	}
}
