package cli

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/graphwake/agent/internal/ci"
	"github.com/graphwake/agent/internal/report"
	"github.com/graphwake/agent/internal/spec"
	"github.com/graphwake/agent/internal/usage"
)

const usageHelp = `usage: graphwake usage --source <preset> [--input <file>] [--url <api-url>] [--service <name>]
                       [--caller-field <field>] [--caller-map <file>] [--mesh istio] [--no-counts] [--dry-run]
       graphwake usage query --source <preset> [--mesh istio]
Reads a gateway log or trace export from --input or stdin and sends Graphwake a summary: which caller used which
endpoint, how often and when last. Other than the one value you choose as the caller name, nothing from a request
is sent. A caller name that matches one of the withholding rules listed in the README is withheld; the rules are a
safety net, not a guarantee, so choose a caller field that holds a client or application name.
--caller-map names a CSV file of match,name rows (an exact value, an address or a CIDR prefix, and the name to send)
that names callers the input only knows by an address or a key; the file is never sent.
--mesh istio (only with --source envoy) reads Istio sidecar logs: the caller is the calling workload's
<namespace>/<service account>, and outbound sidecar lines are left out.
Presets: alb, apigateway, apim, appinsights, datadog, envoy, generic, kong, nginx, otel, traefik. "graphwake usage query" prints the query or configuration that produces the input.
--dry-run prints the summary that would be sent and what is not sent; it sends no summary, it only fetches the
endpoint list with the usage key. In CI always pass --input.
The usage key is read from GRAPHWAKE_USAGE_KEY (--key is accepted but not recommended).
Environment variables (a flag wins over its variable): GRAPHWAKE_USAGE_SOURCE, GRAPHWAKE_USAGE_INPUT,
GRAPHWAKE_USAGE_KEY, GRAPHWAKE_URL (for --url), GRAPHWAKE_USAGE_SERVICE, GRAPHWAKE_USAGE_CALLER_FIELD,
GRAPHWAKE_CALLER_MAP, GRAPHWAKE_MESH, GRAPHWAKE_USAGE_NO_COUNTS, GRAPHWAKE_USAGE_DRY_RUN.`

// usageConfig is the resolved usage configuration: flags first, then GRAPHWAKE_USAGE_* variables (the API URL:
// GRAPHWAKE_URL; the caller map: GRAPHWAKE_CALLER_MAP; the mesh: GRAPHWAKE_MESH).
type usageConfig struct {
	Source, Input, Key, URL, Service, CallerField, CallerMap, Mesh string
	NoCounts, DryRun                                               bool
}

// parseUsage reads the usage flags and fills the gaps from the environment.
func parseUsage(args []string, getenv func(string) string) (usageConfig, error) {
	fs := flag.NewFlagSet("usage", flag.ContinueOnError)
	fs.SetOutput(io.Discard) // never echo flag values (the key) back
	var c usageConfig
	fs.StringVar(&c.Source, "source", "", "")
	fs.StringVar(&c.Input, "input", "", "")
	fs.StringVar(&c.Key, "key", "", "")
	fs.StringVar(&c.URL, "url", "", "")
	fs.StringVar(&c.Service, "service", "", "")
	fs.StringVar(&c.CallerField, "caller-field", "", "")
	fs.StringVar(&c.CallerMap, "caller-map", "", "")
	fs.StringVar(&c.Mesh, "mesh", "", "")
	fs.BoolVar(&c.NoCounts, "no-counts", false, "")
	fs.BoolVar(&c.DryRun, "dry-run", false, "")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return c, errHelp
		}
		return c, errors.New("invalid arguments: " + flagProblem(err))
	}
	if fs.NArg() > 0 {
		return c, errors.New("unexpected argument (flags take the form --name value)")
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	fill := func(v *string, suffix string) {
		if *v == "" {
			*v = getenv("GRAPHWAKE_USAGE_" + suffix)
		}
		*v = strings.TrimSpace(*v)
	}
	fill(&c.Source, "SOURCE")
	fill(&c.Input, "INPUT")
	fill(&c.Key, "KEY")
	fill(&c.Service, "SERVICE")
	fill(&c.CallerField, "CALLER_FIELD")
	if c.CallerMap == "" {
		c.CallerMap = getenv("GRAPHWAKE_CALLER_MAP")
	}
	c.CallerMap = strings.TrimSpace(c.CallerMap)
	if c.Mesh == "" {
		c.Mesh = getenv("GRAPHWAKE_MESH")
	}
	c.Mesh = strings.ToLower(strings.TrimSpace(c.Mesh))
	if !set["no-counts"] {
		c.NoCounts = truthy(getenv("GRAPHWAKE_USAGE_NO_COUNTS"))
	}
	if !set["dry-run"] {
		c.DryRun = truthy(getenv("GRAPHWAKE_USAGE_DRY_RUN"))
	}
	if c.URL == "" {
		c.URL = lookup(getenv, "URL")
	}
	if c.URL == "" {
		c.URL = DefaultAPIURL
	}
	return c, nil
}

// usageStart prepares a usage run: the reporter with every key hidden, then the parsed configuration. ok is false
// when the run is over (help printed, or a configuration problem reported).
func usageStart(args []string, d Deps) (r *report.Reporter, cfg usageConfig, platform ci.Platform, ok bool) {
	getenv := d.Getenv
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	info := ci.Detect(getenv, d.ReadFile)
	r = &report.Reporter{W: d.Out, Platform: info.Platform}
	r.Hide(info.Token)
	// Register every possible key before parsing, so a parse error can never show it.
	for _, name := range []string{"GRAPHWAKE_USAGE_KEY", "GRAPHWAKE_KEY", "DOCSYNC_KEY"} {
		r.Hide(getenv(name))
	}
	for _, v := range keyArgValues(args) {
		r.Hide(v)
	}
	cfg, err := parseUsage(args, getenv)
	r.Hide(cfg.Key)
	if errors.Is(err, errHelp) {
		io.WriteString(d.Out, usageHelp+"\n")
		return r, cfg, info.Platform, false
	}
	if err != nil {
		r.Warn("usage not sent: %s", err.Error())
		return r, cfg, info.Platform, false
	}
	return r, cfg, info.Platform, true
}

// presetName tells a preset name from something else pasted into --source (such as a key): only such a name is
// repeated in a warning, exactly as given (so a registered secret is still masked).
var presetName = regexp.MustCompile(`^[a-z0-9-]{1,20}$`)

// findPreset returns the preset cfg.Source names; ok is false when there is none (problem says why).
func findPreset(source string) (p usage.Preset, problem string, ok bool) {
	names := strings.Join(usage.PresetNames(), ", ")
	if source == "" {
		return p, "no source given (one of: " + names + ")", false
	}
	if p, ok = usage.PresetByName(source); ok {
		return p, "", true
	}
	if presetName.MatchString(source) {
		return p, `unknown source "` + source + `" (one of: ` + names + ")", false
	}
	return p, "unknown source (one of: " + names + ")", false
}

// meshQuery checks --mesh against the preset: "" always works; another value only when the preset reads that mesh
// (envoy: istio). query is the text usage query prints; problem says why the value cannot be used. The value is
// never repeated.
func meshQuery(p usage.Preset, mesh string) (query, problem string) {
	if mesh == "" {
		return p.Query, ""
	}
	if p.MeshQueries == nil {
		return "", "--mesh works only with --source envoy"
	}
	q, ok := p.MeshQueries[mesh]
	if !ok {
		return "", `--mesh takes only "istio"`
	}
	return q, ""
}

// usageQuery prints the preset's query or configuration text (several lines, no network call).
func usageQuery(args []string, d Deps) int {
	r, cfg, _, ok := usageStart(args, d)
	if !ok {
		return 0
	}
	p, problem, ok := findPreset(cfg.Source)
	if !ok {
		r.Warn("%s", problem)
		return 0
	}
	query, problem := meshQuery(p, cfg.Mesh)
	if problem != "" {
		r.Warn("%s", problem)
		return 0
	}
	io.WriteString(d.Out, query)
	return 0
}

// usageCommand runs "graphwake usage" or "graphwake usage query". A bug (a panic) ends it with one fixed warning and
// exit code 0, like every other outcome; what panicked is never printed.
func usageCommand(args []string, d Deps) (code int) {
	defer func() {
		if recover() != nil {
			io.WriteString(d.Out, "WARNING graphwake: usage not sent: internal error\n")
			code = 0
		}
	}()
	if len(args) > 0 && args[0] == "query" {
		return usageQuery(args[1:], d)
	}
	return usageSend(args, d)
}

// usageSend reads the input, matches it to the endpoint templates and sends the summary, or with --dry-run prints
// it. Whatever happens it prints one line (the dry run: the summary) and returns 0.
//
// The dry run sends no summary: buildSummary sees Graphwake only through templateSource, which can fetch the
// templates and nothing else, and Send is called in the send branch alone. cfg.DryRun is read here and nowhere else.
func usageSend(args []string, d Deps) int {
	r, cfg, platform, ok := usageStart(args, d)
	if !ok {
		return 0
	}
	preset, problem, ok := findPreset(cfg.Source)
	if !ok {
		r.Warn("usage not sent: %s", problem)
		return 0
	}
	if _, problem := meshQuery(preset, cfg.Mesh); problem != "" {
		r.Warn("usage not sent: %s", problem)
		return 0
	}
	if cfg.Key == "" {
		r.Warn("usage not sent: no usage key (set GRAPHWAKE_USAGE_KEY)")
		return 0
	}
	if !spec.IsURL(cfg.URL) {
		r.Warn("usage not sent: GRAPHWAKE_URL must be an http(s) URL")
		return 0
	}
	callers, problem := loadCallerMap(cfg.CallerMap)
	if problem != "" {
		r.Warn("usage not sent: %s", problem)
		return 0
	}
	in, closeInput, problem := openUsageInput(cfg.Input, d.Stdin)
	if problem != "" {
		r.Warn("usage not sent: %s", problem)
		return 0
	}
	defer closeInput()

	ctx := context.Background()
	s, ok := buildSummary(ctx, r, cfg, preset, in, callers, d.Version, newUsageClient(cfg, d, platform))
	if !ok {
		return 0
	}
	if cfg.DryRun {
		usage.RenderDryRun(d.Out, s.body, s.unmatched, s.snap.WithheldRequests, s.snap.AnonymousRequests)
		if callers != nil {
			fmt.Fprintf(d.Out, "Mapped by caller map: %d\n", s.mapped)
			fmt.Fprintf(d.Out, "Left unnamed: %d\n", usage.AddCount(s.snap.WithheldRequests, s.snap.AnonymousRequests))
		}
		if s.skipped > 0 {
			io.WriteString(d.Out, unreadLines(s.skipped)+"\n")
		}
		if s.outbound > 0 {
			io.WriteString(d.Out, outboundLines(s.outbound)+"\n")
		}
		if s.partial {
			io.WriteString(d.Out, "Note: the export was incomplete ("+partialReason+").\n")
		}
		if len(s.snap.Rows) == 0 { // sendSummary never sends a summary without rows
			io.WriteString(d.Out, "Note: this summary has no rows, so it would not be sent.\n")
		}
		return 0
	}
	sendSummary(ctx, r, s, newUsageClient(cfg, d, platform))
	return 0
}

// templateSource is all that building a summary needs from Graphwake: it can fetch the templates and nothing else.
type templateSource interface {
	Templates(ctx context.Context) (usage.Templates, usage.Result)
}

// summary is a built and encoded usage summary with what is not sent (the dry run prints the unmatched table).
type summary struct {
	snap      usage.Snapshot
	body      []byte // the encoded snap, exactly as it is sent
	unmatched []usage.PrefixCount
	requests  int64 // every request read, saturating
	mapped    int64 // requests the caller map named, saturating
	skipped   int64 // lines or elements the preset could not read
	outbound  int64 // service mesh sidecar lines of the client side, left out
	partial   bool  // the tool said its export is incomplete
}

func newUsageClient(cfg usageConfig, d Deps, platform ci.Platform) *usage.Client {
	sleep := d.Sleep
	if sleep == nil {
		sleep = spec.SleepContext
	}
	return &usage.Client{
		BaseURL:   cfg.URL,
		Key:       cfg.Key,
		UserAgent: "graphwake-agent/" + d.Version + " (" + string(platform) + ")",
		HTTP:      d.HTTP,
		Sleep: func(ctx context.Context, wait time.Duration) error {
			sleep(ctx, wait)
			return ctx.Err()
		},
	}
}

// buildSummary fetches the templates, reads the input into an aggregate and encodes the snapshot. ok is false when
// the run is over (the reason was reported).
func buildSummary(ctx context.Context, r *report.Reporter, cfg usageConfig, preset usage.Preset, in io.Reader,
	callers *usage.CallerMap, version string, graphwake templateSource) (s summary, ok bool) {
	templates, res := graphwake.Templates(ctx)
	if !res.OK {
		r.Warn("%s", res.Warning)
		return s, false
	}
	matcher, err := usage.NewMatcher(templates, cfg.Service)
	if err != nil {
		// The error names the service; it is not repeated.
		r.Warn("usage not sent: --service names no service in the endpoint list Graphwake sent")
		return s, false
	}

	agg := usage.NewAggregator(matcher, cfg.NoCounts)
	var records int64
	content := &contentReader{r: in}
	parsed, err := preset.Parse(content, usage.ParseOptions{CallerField: cfg.CallerField, Mesh: cfg.Mesh}, func(rec usage.Record) {
		records++
		s.requests = usage.AddCount(s.requests, max(rec.Count, 1))
		if mapCaller(callers, &rec, preset.AddressFirst) {
			s.mapped = usage.AddCount(s.mapped, max(rec.Count, 1))
		}
		agg.Add(rec)
	})
	s.skipped, s.partial, s.outbound = parsed.Skipped, parsed.Partial, parsed.Outbound
	if s.partial && records == 0 {
		r.Warn("usage not sent: the export was incomplete (%s) and held no requests", partialReason)
		return s, false
	}
	if err != nil {
		r.Warn("usage not sent: the input could not be read")
		return s, false
	}
	if records == 0 && s.outbound > 0 { // also when some lines could not be read
		r.Warn("usage not sent: the input held only outbound sidecar lines; collect the inbound (server) sidecar log " +
			"(see graphwake usage query --source envoy --mesh istio)")
		return s, false
	}
	if records == 0 && s.skipped == 0 {
		if content.seen {
			r.Warn("usage not sent: the input held no requests")
		} else if cfg.Input != "" {
			r.Warn("usage not sent: the input file is empty")
		} else {
			r.Warn("usage not sent: %s", noInput)
		}
		return s, false
	}

	s.snap, err = agg.Snapshot(preset.Name, version)
	var tooMany *usage.TooManyCallersError
	if errors.As(err, &tooMany) {
		r.Warn("usage not sent: too many distinct callers (more than %d, limit %d). The caller field may identify end "+
			"users; choose another with --caller-field", tooMany.Limit, tooMany.Limit)
		return s, false
	}
	if errors.Is(err, usage.ErrTooLarge) {
		r.Warn("usage not sent: the summary is too large")
		return s, false
	}
	if err != nil {
		r.Warn("usage not sent: the summary could not be built")
		return s, false
	}
	if s.body, err = usage.Encode(s.snap); err != nil {
		r.Warn("usage not sent: the summary is too large")
		return s, false
	}
	s.unmatched = agg.UnmatchedByPrefix()
	return s, true
}

// sendSummary sends a summary that has rows and prints the outcome. A summary without rows is not sent; the
// warning says why.
func sendSummary(ctx context.Context, r *report.Reporter, s summary, client *usage.Client) {
	if len(s.snap.Rows) == 0 {
		r.Warn("usage not sent: %s", emptySummary(s.snap, s.requests))
		return
	}
	res := client.Send(ctx, s.body)
	if !res.OK {
		r.Warn("%s", res.Warning)
		return
	}
	r.Info("%s", res.Info+usageNotes(s.snap, s.skipped, s.outbound, res.SkippedRows, s.partial))
}

const noInput = "no input (give --input or pipe a file)"

// loadCallerMap reads the --caller-map file; nil when none is given. problem is the warning when it cannot be used:
// it names a bad row by its number, never the path or a row's content.
func loadCallerMap(path string) (m *usage.CallerMap, problem string) {
	if path == "" {
		return nil, ""
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, "the caller map file could not be opened"
	}
	defer f.Close()
	if m, err = usage.LoadCallerMap(f); err != nil {
		return nil, err.Error() // LoadCallerMap's errors hold a row number at most
	}
	return m, ""
}

// mapCaller names rec's caller from the map: its map-only key against the exact rows first, then its caller against
// the exact rows, then the longest prefix holding its client address (or its caller, when that is an address). With
// addressFirst (alb, where the client address beats the user agent) the prefix rows on the client address come
// first, then the key, then the caller. A hit replaces rec.Caller, which then still goes through the withholding
// guard; without one rec is left as it is, and its key is never the caller. mapped reports a hit.
func mapCaller(m *usage.CallerMap, rec *usage.Record, addressFirst bool) (mapped bool) {
	var name string
	var ok bool
	if addressFirst {
		name, ok = m.AddrName(rec.ClientAddr)
	}
	if !ok {
		name, ok = m.KeyName(rec.CallerKey)
	}
	if !ok {
		name, ok = m.Name(rec.Caller, rec.ClientAddr)
	}
	if ok {
		rec.Caller = name
	}
	return ok
}

// contentReader passes reads through and notes whether anything but white space and a byte order mark went by: an
// input with content that held no requests is told from an empty one.
type contentReader struct {
	r    io.Reader
	seen bool
}

func (c *contentReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if !c.seen && len(bytes.Trim(p[:n], " \t\r\n\xef\xbb\xbf")) > 0 {
		c.seen = true
	}
	return n, err
}

// partialReason is why an export counts as incomplete; a fixed sentence, never input data.
const partialReason = "the tool reported a timeout or a warning"

// openUsageInput opens the --input file, else standard input when something is piped into it. A terminal is no
// input: reading it would wait for typing. problem is the warning when there is nothing to read; the path is never
// part of it.
func openUsageInput(path string, stdin io.Reader) (in io.Reader, closeInput func(), problem string) {
	if path != "" {
		f, err := os.Open(path)
		if err != nil {
			return nil, nil, "the input file could not be opened"
		}
		return f, func() { f.Close() }, ""
	}
	if stdin == nil {
		return nil, nil, noInput
	}
	if f, ok := stdin.(*os.File); ok {
		if fi, err := f.Stat(); err != nil || fi.Mode()&os.ModeCharDevice != 0 {
			return nil, nil, noInput
		}
	}
	return stdin, func() {}, ""
}

// emptySummary says why a summary without rows is not sent.
func emptySummary(snap usage.Snapshot, requests int64) string {
	switch {
	case snap.AnonymousRequests == requests:
		return "no caller names were found in the input. Check --caller-field"
	case snap.UnmatchedRequests == 0:
		return "no caller name could be sent: every name was withheld (it matched a withholding rule: see the README) " +
			"or was missing. Check --caller-field"
	}
	return "nothing in the input matched an endpoint"
}

// unreadLines says how many lines or elements the preset could not read ("1 line could not be read."): a sentence of
// the success line, and a line of its own after a --dry-run summary.
func unreadLines(skipped int64) string {
	return usage.Plural(skipped, "line", "lines") + " could not be read."
}

// outboundLines says how many outbound sidecar lines were left out ("1 outbound sidecar line was left out (only the
// inbound log counts)."): a sentence of the success line, and a line of its own after a --dry-run summary.
func outboundLines(n int64) string {
	verb := " were"
	if n == 1 {
		verb = " was"
	}
	return usage.Plural(n, "outbound sidecar line", "outbound sidecar lines") + verb + " left out (only the inbound log counts)."
}

// usageNotes are the sentences after the success line: what was counted but not sent, the lines the parser
// skipped, the outbound sidecar lines left out, the rows the server did not accept and, last, whether the tool said
// its export is incomplete.
func usageNotes(snap usage.Snapshot, skipped, outbound, notAccepted int64, partial bool) string {
	var b strings.Builder
	if n := snap.UnmatchedRequests; n > 0 {
		b.WriteString(" " + usage.Plural(n, "request", "requests") + " matched no endpoint.")
	}
	if n := snap.AnonymousRequests; n > 0 {
		b.WriteString(" " + usage.Plural(n, "request", "requests") + " had no caller name.")
	}
	if n := snap.WithheldRequests; n == 1 {
		b.WriteString(" 1 request was withheld because the caller name looked personal.")
	} else if n > 1 {
		b.WriteString(" " + usage.Plural(n, "request", "requests") + " were withheld because the caller name looked personal.")
	}
	if skipped > 0 {
		b.WriteString(" " + unreadLines(skipped))
	}
	if outbound > 0 {
		b.WriteString(" " + outboundLines(outbound))
	}
	if notAccepted == 1 {
		b.WriteString(" 1 row was not accepted.")
	} else if notAccepted > 1 {
		b.WriteString(fmt.Sprintf(" %d rows were not accepted.", notAccepted))
	}
	if partial {
		b.WriteString(" The export was incomplete (" + partialReason + ").")
	}
	return b.String()
}
