package usage

import (
	"io"
	"net/netip"
	"strings"
)

// albQuery says how to get the access log the alb preset reads: the load balancer's own access logs, as it writes
// them to S3. Nothing in the log format is configurable.
const albQuery = `# AWS Application Load Balancer: turn on access logs, which the load balancer writes to an
# S3 bucket as .log.gz files (the bucket needs the bucket policy AWS documents for them):
#   aws elbv2 modify-load-balancer-attributes --load-balancer-arn <load balancer ARN> \
#     --attributes Key=access_logs.s3.enabled,Value=true Key=access_logs.s3.bucket,Value=<bucket>
# Then send the .log.gz files as they are: compressed, one file or several joined with cat.
#   aws s3 cp s3://<bucket>[/<prefix>]/AWSLogs/<account id>/elasticloadbalancing/<region>/<yyyy>/<mm>/<dd>/ alb-logs/ \
#     --recursive --exclude '*' --include '*.log.gz'
#   cat alb-logs/*.log.gz | graphwake usage --source alb
# One file can also be streamed: aws s3 cp s3://<bucket>/<key>.log.gz - | graphwake usage --source alb
# The request line gives the method, host and path; the query string is dropped in the agent.
# The caller:
# 1. with --caller-map, a CIDR row that holds the client address (client:port) names it;
# 2. else the first product of the user agent, without its version ("checkout-service/2.4.1
#    (linux)" gives checkout-service), which an exact row of the map may rename;
# 3. a browser (Mozilla) or a generic HTTP library (curl, okhttp, python-requests, Java,
#    aws-sdk-*, ...) names no caller, unless an exact row of the caller map names it (the
#    product as the log writes it, such as okhttp,payments-android): it is unnamed.
# Let every service send its own user agent, <service-name>/<version>.
# The client address and the user agent are never sent.
`

// albPreset reads the access log entries of an Application Load Balancer: space-separated fields in a fixed order,
// some of them in double quotes, plain or gzip (as written to S3). Only the first 14 fields are read; AWS adds new
// fields at the end of the line, so a line may carry any number after them. A line in another format is skipped
// and counted.
//
// The client address only feeds the caller map's CIDR rows, which for this preset come before the caller value
// (AddressFirst).
var albPreset = Preset{Name: "alb", DefaultKind: "client", Parse: parseALB, Query: albQuery, AddressFirst: true}

// albTypes are the documented values of the type field; AWS says to ignore any other.
var albTypes = map[string]bool{"http": true, "https": true, "h2": true, "grpcs": true, "ws": true, "wss": true}

// genericUserAgents are the user agent products that name a library everyone uses rather than a team: such a user
// agent names no caller. Compared ignoring case; an entry ending in "*" is a prefix.
var genericUserAgents = []string{
	"okhttp", "python-requests", "python-urllib3", "aiohttp", "Go-http-client", "axios", "node-fetch", "undici",
	"curl", "Wget", "Java", "Apache-HttpClient", "ReactorNetty", "RestSharp", ".NET", "PostmanRuntime", "aws-sdk-*",
	"Boto3", "Botocore", "Amazon", "Python-urllib", "grpc-*", "Ruby", "Faraday", "GuzzleHttp", "Dart", "Dalvik",
}

func parseALB(r io.Reader, _ ParseOptions, emit func(Record)) (ParseResult, error) {
	br, _, ok, err := openInput(r)
	if err != nil || !ok {
		return finish("alb", 0, 0, err)
	}
	var read, skipped int64
	err = eachLine(br, func(line []byte) bool {
		if line == nil { // longer than maxLineBytes
			skipped++
		} else if rec, ok := albRecord(string(line)); ok {
			emit(rec)
			read++
		} else {
			skipped++
		}
		return true
	})
	return finish("alb", read, skipped, err)
}

// albRecord reads one entry. Fields 1 to 12 hold no space; 13 (the request line) and 14 (the user agent) are in
// double quotes. Of the user agent only its first product is read, so its closing quote is never looked for.
func albRecord(line string) (Record, bool) {
	var fields [12]string
	rest := line
	for i := range fields {
		var ok bool
		if fields[i], rest, ok = strings.Cut(rest, " "); !ok || fields[i] == "" {
			return Record{}, false
		}
	}
	if !albTypes[fields[0]] {
		return Record{}, false
	}
	day, ok := parseDay(fields[1])
	if !ok {
		return Record{}, false
	}
	// The request line: the first quote after the opening one closes it, and the user agent's quote must follow.
	if !strings.HasPrefix(rest, `"`) {
		return Record{}, false
	}
	request, ua, ok := strings.Cut(rest[1:], `" "`)
	if !ok || strings.Contains(request, `"`) {
		return Record{}, false
	}
	method, host, path, ok := albRequest(request)
	if !ok {
		return Record{}, false
	}
	rec := Record{Kind: "client", Method: method, Host: host, Path: path, Count: 1, Day: day}
	if ap, err := netip.ParseAddrPort(fields[3]); err == nil {
		rec.ClientAddr = ap.Addr().Unmap()
	}
	// A generic product names no caller by itself; it is only the map-only key, so that an exact row of the caller
	// map can still name it (after the CIDR rows: AddressFirst).
	if product, ok := uaProduct(ua); ok && isGenericUserAgent(product) {
		rec.CallerKey = product
	} else if ok {
		rec.Caller = product
	}
	return rec, true
}

// albRequest splits a request line, "GET https://api.example.com:443/orders/8812?x=1 HTTP/1.1", into its upper-case
// method, its lower-case host without the port and its path. The query string and fragment are dropped first. ok is
// false for anything else: a request field that is not an HTTP request line is skipped.
func albRequest(request string) (method, host, path string, ok bool) {
	method, rest, ok := strings.Cut(request, " ")
	if !ok || method == "-" || !isToken(method) {
		return "", "", "", false
	}
	target, version, ok := strings.Cut(rest, " ")
	if !ok || !strings.HasPrefix(version, "HTTP/") || strings.Contains(version, " ") {
		return "", "", "", false
	}
	if i := strings.IndexAny(target, "?#"); i >= 0 {
		target = target[:i]
	}
	_, target, ok = strings.Cut(target, "://")
	if !ok {
		return "", "", "", false
	}
	authority, path, ok := strings.Cut(target, "/")
	if !ok || authority == "" {
		return "", "", "", false
	}
	host = hostName(authority)
	if host == "" {
		return "", "", "", false
	}
	return strings.ToUpper(method), host, "/" + path, true
}

// uaProduct returns the first product name of a user agent, without its version: "checkout-service/2.4.1 (linux)"
// gives "checkout-service". ok is false when the user agent does not start with a product ("-", empty, a comment,
// a version alone) or the product is an IP address.
func uaProduct(ua string) (string, bool) {
	end := 0
	for end < len(ua) && isTokenChar(ua[end]) {
		end++
	}
	product := ua[:end]
	if product == "" || product == "-" {
		return "", false
	}
	if end < len(ua) {
		switch ua[end] {
		case '/', ' ', '"':
		default:
			return "", false
		}
	}
	if _, err := netip.ParseAddr(product); err == nil {
		return "", false
	}
	return product, true
}

// isGenericUserAgent reports whether a product is in genericUserAgents or is Mozilla (a browser).
func isGenericUserAgent(product string) bool {
	if strings.EqualFold(product, "Mozilla") {
		return true
	}
	for _, g := range genericUserAgents {
		if prefix, ok := strings.CutSuffix(g, "*"); ok {
			if len(product) >= len(prefix) && strings.EqualFold(product[:len(prefix)], prefix) {
				return true
			}
		} else if strings.EqualFold(product, g) {
			return true
		}
	}
	return false
}

// isToken reports whether s is a non-empty HTTP token (RFC 9110), as a method or a product name is.
func isToken(s string) bool {
	for i := 0; i < len(s); i++ {
		if !isTokenChar(s[i]) {
			return false
		}
	}
	return s != ""
}

func isTokenChar(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	}
	return strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
}
