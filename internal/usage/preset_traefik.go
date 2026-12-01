package usage

import (
	"io"
	"net/netip"
	"strings"
)

// traefikQuery is the Traefik static configuration that writes the access log the traefik preset reads.
const traefikQuery = `# Traefik: write the access log as JSON and keep the header that names the caller (static
# configuration, traefik.yml), then send the file. One JSON object per line.
accessLog:
  filePath: /var/log/traefik/access.log
  format: json
  fields:
    headers:
      names:
        X-Client-Id: keep
# The same as command-line flags:
#   --accesslog=true --accesslog.filepath=/var/log/traefik/access.log
#   --accesslog.format=json --accesslog.fields.headers.names.X-Client-Id=keep
# The caller is the kept X-Client-Id request header (written as request_X-Client-Id); a
# request without it has no caller name. The basic auth user (ClientUsername; also the
# forward auth user when its headerField is set) may be a person, so it is read only with
# --caller-field ClientUsername. The client address (ClientHost) is never sent: for a
# request without the header it can find a name in a --caller-map file of CIDR rows; a
# request the header names is never renamed by such a row. The query string of
# RequestPath is dropped before matching.
# Send the file, for example:
#   graphwake usage --source traefik --input /var/log/traefik/access.log
# Lines that are not access log lines are skipped and counted.
`

// traefikPreset reads a Traefik access log written as JSON (traefikQuery), one JSON object per line. A line in
// another format (the common format, Traefik's own log) is skipped and counted.
var traefikPreset = Preset{Name: "traefik", DefaultKind: "client", Parse: parseTraefik, Query: traefikQuery}

// traefikCaller is the member Traefik writes for the kept X-Client-Id request header.
const traefikCaller = "request_X-Client-Id"

func parseTraefik(r io.Reader, opts ParseOptions, emit func(Record)) (ParseResult, error) {
	callerField := opts.CallerField
	if callerField == "" {
		callerField = traefikCaller
	}
	br, _, ok, err := openInput(r)
	if err != nil || !ok {
		return finish("traefik", 0, 0, err)
	}
	// Line by line, never as one JSON array: the log is lines.
	var read, skipped int64
	err = eachLine(br, func(line []byte) bool {
		if line == nil { // longer than maxLineBytes
			skipped++
		} else if rec, ok := traefikRecord(line, callerField); ok {
			emit(rec)
			read++
		} else {
			skipped++
		}
		return true
	})
	return finish("traefik", read, skipped, err)
}

// traefikRecord reads one line. RequestPath carries the query string, which tableRecord drops; RequestHost has no
// port. RequestCount is Traefik's running request number, not a count: every line is one request. Traefik writes "-"
// for a value it does not have (ClientUsername without a user); "-" and "" are no value. ClientHost is only the
// record's map-only ClientAddr, never its caller, and only when the caller field names no caller: the header is the
// caller and the address a fallback, so an address row never renames a caller the header named (Traefik often sits
// behind a NAT or a load balancer, where one address range holds every caller).
func traefikRecord(line []byte, callerField string) (Record, bool) {
	o, ok := decodeObject(line)
	if !ok {
		return Record{}, false
	}
	f := rowFields{get: o.get}
	r := Record{
		Caller: strings.TrimSpace(noDash(f.field(callerField))),
		Kind:   "client",
		Method: noDash(f.field("RequestMethod")),
		Host:   noDash(f.field("RequestHost")),
		Path:   f.field("RequestPath"),
	}
	day := f.field("StartUTC")
	host := noDash(f.field("ClientHost"))
	if addr, err := netip.ParseAddr(host); err == nil && r.Caller == "" {
		r.ClientAddr = addr.Unmap()
	}
	if f.bad {
		return Record{}, false
	}
	return tableRecord(r, "", day)
}
