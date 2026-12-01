package usage

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"sort"
	"strings"
)

// CallerMap is the --caller-map file: rows of match,name that turn a caller value the input holds (an address, an
// API key id, a client id, a user agent) into the name sent to Graphwake. The file and its match values never leave
// the agent; only a mapped name can, and it still goes through the withholding guard. A nil *CallerMap maps nothing.
type CallerMap struct {
	exact    map[string]string
	prefixes []callerPrefix // longest first; of equal length, in file order
}

type callerPrefix struct {
	prefix netip.Prefix
	name   string
}

// LoadCallerMap reads a caller map: CSV, two columns, match and name, with an optional header line "match,name" (any
// case) first. A match that is an address or a CIDR prefix ("10.2.0.0/16") is a prefix row (a bare address is a
// one-address prefix); any other match ("okhttp/4.9.3", an API key id) is an exact row. Blank lines are passed
// over. A row that cannot be used (not two columns, an empty match or name, an invalid prefix, a match an earlier row
// has) stops the load: the error names the row by its line number and never holds its content.
func LoadCallerMap(r io.Reader) (*CallerMap, error) {
	m := &CallerMap{exact: map[string]string{}}
	seen := map[netip.Prefix]bool{}
	br := bufio.NewReader(r)
	if bom, _ := br.Peek(3); bytes.Equal(bom, []byte("\xef\xbb\xbf")) {
		_, _ = br.Discard(3)
	}
	rows := 0
	for row := 1; ; row++ {
		line, tooLong, err := readLine(br)
		if err != nil && err != io.EOF {
			return nil, errors.New("the caller map could not be read")
		}
		bad := func(why string) error { return fmt.Errorf("caller map row %d: %s", row, why) }
		if tooLong {
			return nil, bad("the row is too long")
		}
		if text := strings.TrimSpace(string(line)); text != "" {
			rows++
			fields, ok := splitCSVLine(text)
			if !ok || len(fields) != 2 {
				return nil, bad("a row needs two columns, match and name")
			}
			match, name := strings.TrimSpace(fields[0]), strings.TrimSpace(fields[1])
			header := strings.EqualFold(match, "match") && strings.EqualFold(name, "name")
			switch {
			case header && rows == 1:
			case header:
				return nil, bad("the header line must be the first row")
			case match == "":
				return nil, bad("the match is empty")
			case name == "":
				return nil, bad("the name is empty")
			default:
				prefix, isPrefix, valid := parseMatchPrefix(match)
				_, known := m.exact[match]
				switch {
				case !valid:
					return nil, bad("the CIDR is not valid")
				case isPrefix && seen[prefix], !isPrefix && known:
					return nil, bad("an earlier row has the same match")
				case isPrefix:
					seen[prefix] = true
					m.prefixes = append(m.prefixes, callerPrefix{prefix, name})
				default:
					m.exact[match] = name
				}
			}
		}
		if err == io.EOF {
			break
		}
	}
	sort.SliceStable(m.prefixes, func(i, j int) bool { return m.prefixes[i].prefix.Bits() > m.prefixes[j].prefix.Bits() })
	return m, nil
}

// parseMatchPrefix tells a prefix match from an exact one: a match that is an address, or whose part before a "/"
// is one, is a prefix (masked; an IPv4-mapped one is read as IPv4), and valid is false when it is not a valid prefix.
// Anything else is exact.
func parseMatchPrefix(match string) (p netip.Prefix, isPrefix, valid bool) {
	addrPart, _, hasBits := strings.Cut(match, "/")
	addr, err := netip.ParseAddr(addrPart)
	if err != nil {
		return p, false, true
	}
	if !hasBits {
		addr = addr.Unmap()
		return netip.PrefixFrom(addr, addr.BitLen()), true, true
	}
	if p, err = netip.ParsePrefix(match); err != nil {
		return p, true, false
	}
	if p.Addr().Is4In6() && p.Bits() >= 96 {
		p = netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96)
	}
	return p.Masked(), true, true
}

// Name returns the name for a caller: value (surrounding space trimmed) against the exact rows first, then the
// longest prefix that holds addr, or that holds value when addr is not set and value is an address. ok is false
// when no row matches.
func (m *CallerMap) Name(value string, addr netip.Addr) (string, bool) {
	if m == nil {
		return "", false
	}
	value = strings.TrimSpace(value)
	if name, ok := m.exact[value]; ok {
		return name, true
	}
	if !addr.IsValid() {
		addr, _ = netip.ParseAddr(value)
	}
	return m.AddrName(addr)
}

// AddrName returns the name of the longest prefix row that holds addr. ok is false when addr is not set or no
// prefix row holds it.
func (m *CallerMap) AddrName(addr netip.Addr) (string, bool) {
	if m == nil || !addr.IsValid() {
		return "", false
	}
	addr = addr.Unmap()
	for _, p := range m.prefixes {
		if p.prefix.Contains(addr) {
			return p.name, true
		}
	}
	return "", false
}

// KeyName returns the name for a map-only key (Record.CallerKey). A key is tried against the exact rows alone, never
// against a prefix. Like Name's value, the key is trimmed first.
func (m *CallerMap) KeyName(key string) (string, bool) {
	if m == nil {
		return "", false
	}
	name, ok := m.exact[strings.TrimSpace(key)]
	return name, ok
}
