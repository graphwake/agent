package usage

import (
	"encoding/json"
	"io"
	"strings"
	"time"
)

// apigatewayQuery is the access log format (REST API and HTTP API) that writes the log the apigateway preset reads,
// and the command that exports it from CloudWatch Logs.
const apigatewayQuery = `# Amazon API Gateway: turn on access logging to CloudWatch Logs for the stage, with the
# format of your API type (one line), then export the log and send the file.
# REST API:
{"time":"$context.requestTime","method":"$context.httpMethod","host":"$context.domainName","route":"$context.resourcePath","caller":"$context.authorizer.principalId","apiKeyId":"$context.identity.apiKeyId","clientId":"$context.authorizer.claims.client_id"}
# HTTP API:
{"time":"$context.requestTime","method":"$context.httpMethod","host":"$context.domainName","route":"$context.routeKey","caller":"$context.authorizer.clientName","clientId":"$context.authorizer.claims.client_id"}
# "route" is the route template, such as /orders/{id}; the request path is not logged.
# A $default route or a {proxy+} route has no template and counts as matching no endpoint.
# The caller comes from what your API uses:
# - Lambda authorizer: "caller". REST API: the principalId it returns. HTTP API: a key of
#   the context map it returns; replace clientName with your key.
# - API key (REST API only): "apiKeyId" is a random-looking id. Name it with --caller-map
#   (a row "<key id>,<client name>"); without a row it names no caller and is never sent.
# - Cognito or JWT authorizer: "clientId" (the client_id claim); name it with --caller-map
#   in the same way. The client_id claim is in access tokens; an ID token carries the client
#   id in its "aud" claim instead.
# A key id or client id the map holds wins over "caller". Leave out what your API does not use.
# Export the last 7 days, one log line per line:
#   aws logs filter-log-events --log-group-name <log group> \
#     --start-time $(( ($(date +%s) - 7*86400) * 1000 )) \
#     --output text --query 'events[].[message]' > apigateway-usage.jsonl
# The answer of --output json --query 'events[].message' (a JSON array of lines) is read too.
`

// apigatewayPreset reads an access log written in apigatewayQuery's formats, one JSON object per line, or the JSON
// array of those lines (as strings) that the CloudWatch Logs export can give. A line in another format is skipped
// and counted.
var apigatewayPreset = Preset{Name: "apigateway", DefaultKind: "client", Parse: parseAPIGateway, Query: apigatewayQuery}

// clfTimeLayout is $context.requestTime's format (dd/MMM/yyyy:HH:mm:ss +-hhmm).
const clfTimeLayout = "02/Jan/2006:15:04:05 -0700"

func parseAPIGateway(r io.Reader, opts ParseOptions, emit func(Record)) (ParseResult, error) {
	callerField := opts.CallerField
	if callerField == "" {
		callerField = "caller"
	}
	br, first, ok, err := openInput(r)
	if err != nil || !ok {
		return finish("apigateway", 0, 0, err)
	}
	read, skipped, err := eachJSONValue(br, first, func(raw []byte) bool {
		if len(raw) > 0 && raw[0] == '"' { // a line held as a JSON string
			var line string
			if json.Unmarshal(raw, &line) != nil {
				return false
			}
			raw = []byte(line)
		}
		rec, ok := apigatewayRecord(raw, callerField)
		if ok {
			emit(rec)
		}
		return ok
	})
	return finish("apigateway", read, skipped, err)
}

// apigatewayRecord reads one log line. "route" is a template already (REST resourcePath, HTTP routeKey), so it is
// the record's path as it is. A route without a template ($default, a greedy {name+} segment) gives a record with
// neither method nor path, which matches no endpoint: it counts as unmatched and nothing of its route is kept.
//
// The caller is the "caller" member (or --caller-field, which can never name apiKeyId or clientId: those ids are
// never a caller); the API key id, else the client id, is the record's CallerKey, which only the caller map's exact
// rows are tried against. "-" or "" in any of them is no value.
func apigatewayRecord(raw []byte, callerField string) (Record, bool) {
	o, ok := decodeObject(raw)
	if !ok {
		return Record{}, false
	}
	f := rowFields{get: o.get}
	r := Record{
		Caller: noDash(f.field(callerField)),
		Kind:   "client",
		Method: strings.ToUpper(noDash(f.field("method"))),
		Host:   f.field("host"),
	}
	if isKeyMember(callerField) {
		r.Caller = ""
	}
	route := f.field("route")
	stamp := f.field("time")
	r.CallerKey = noDash(f.field("apiKeyId"))
	if r.CallerKey == "" {
		r.CallerKey = noDash(f.field("clientId"))
	}
	if f.bad {
		return Record{}, false
	}
	t, err := time.Parse(clfTimeLayout, stamp)
	if err != nil {
		return Record{}, false
	}
	day := t.UTC().Format(dayLayout)

	routeMethod, path, ok := splitRoute(route)
	if !ok {
		return Record{}, false
	}
	if path == "" { // no template
		r.Method, r.Host, r.Count, r.Day = "", hostName(r.Host), 1, day
		return r, true
	}
	if r.Method == "" && routeMethod != "ANY" {
		r.Method = routeMethod
	}
	r.Path = path
	return tableRecord(r, "", day)
}

// splitRoute splits an HTTP API route key ("GET /orders/{id}") into its method and path; a REST resource path has no
// method. path is "" for a route without a template: $default, or a path with a greedy segment ({proxy+}). ok is
// false for anything else that is not a path.
func splitRoute(route string) (method, path string, ok bool) {
	if route == "$default" {
		return "", "", true
	}
	path = route
	if i := strings.IndexByte(route, ' '); i >= 0 {
		method, path = strings.ToUpper(route[:i]), strings.TrimSpace(route[i+1:])
	}
	if !strings.HasPrefix(path, "/") {
		return "", "", false
	}
	for _, seg := range strings.Split(path, "/") {
		if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "+}") {
			return method, "", true
		}
	}
	return method, path, true
}

// isKeyMember reports whether a member name is one of the map-only key members (compared ignoring case, as
// jsonObject.get looks members up).
func isKeyMember(name string) bool {
	return strings.EqualFold(name, "apiKeyId") || strings.EqualFold(name, "clientId")
}

// noDash returns "" for "-", which API Gateway may write for a variable that has no value.
func noDash(s string) string {
	if s == "-" {
		return ""
	}
	return s
}
