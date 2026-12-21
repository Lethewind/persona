package hubcli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/causaltrace"
	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/managerconf"
)

// Trace runs `personad trace` / `personad hub trace` / `persona-hub trace` to inspect
// bounded in-memory causal trace spans across the local hub, connected managers, and optionally nodes.
func Trace(ctx context.Context, args []string, out io.Writer) error {
	return traceWithPrefix(ctx, Word, args, out)
}

// TraceTopLevel runs top-level `personad trace ...` without the "hub " subcommand prefix in usage text.
func TraceTopLevel(ctx context.Context, args []string, out io.Writer) error {
	return traceWithPrefix(ctx, "", args, out)
}

func traceWithPrefix(ctx context.Context, prefix string, args []string, out io.Writer) error {
	fs := flag.NewFlagSet(prefix+"trace", flag.ContinueOnError)
	includeNodes := fs.Bool("nodes", false, "also query connected nodes over their managers")
	asJSON := fs.Bool("json", false, "print the raw JSON TraceQueryResult")
	recent := fs.Bool("recent", false, "show the most recent spans across all traces")
	limit := fs.Int("limit", 0, "maximum spans to return (default 200 by id, 50 for --recent, max 500)")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), traceUsage(prefix))
		fs.PrintDefaults()
	}

	reordered := reorderTraceArgs(args)
	if err := fs.Parse(reordered); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return clitext.UsageError(traceUsage(prefix))
	}
	limitSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "limit" {
			limitSet = true
		}
	})
	if *limit < 0 || (limitSet && *limit == 0) {
		return clitext.UsageError("--limit must be positive\n" + traceUsage(prefix))
	}
	if fs.NArg() > 1 {
		return clitext.UsageError(traceUsage(prefix))
	}
	id := strings.TrimSpace(fs.Arg(0))
	if *recent && id != "" {
		return clitext.UsageError("--recent cannot be combined with a trace or lineage id\n" + traceUsage(prefix))
	}
	if !*recent && id == "" {
		return clitext.UsageError(traceUsage(prefix))
	}
	if id != "" && !causaltrace.ValidTraceID(id) && !causaltrace.ValidLineageID(id) {
		return clitext.UsageError(fmt.Sprintf("invalid trace_id or lineage_id %q\n%s", id, traceUsage(prefix)))
	}

	listen, token, err := loadLocalHubTarget()
	if err != nil {
		return err
	}
	res, err := fetchHubTraces(ctx, managerconf.CLIHubURL(listen), token, id, *limit, *includeNodes, &http.Transport{
		Proxy:       nil,
		DialContext: managerconf.CLIDial,
	})
	if err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(res)
	}
	FormatTraceResult(out, res)
	return nil
}

func traceUsage(prefix string) string {
	return "usage: " + clitext.CommandName() + " " + prefix + "trace [<id> | --recent] [--nodes] [--limit N] [--json]"
}

// reorderTraceArgs places known flags before positional arguments so `trace <id> --nodes --json` works.
func reorderTraceArgs(args []string) []string {
	var flags, pos []string
	var sawEnd bool
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			sawEnd = true
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			flags = append(flags, a)
			if (a == "-limit" || a == "--limit") && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		pos = append(pos, a)
	}
	if sawEnd && len(pos) > 0 {
		return append(append(flags, "--"), pos...)
	}
	return append(flags, pos...)
}

func loadLocalHubTarget() (listen, token string, err error) {
	cfgPath := filepath.Join(identity.HomeDir(), "hub.json")
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return "", "", fmt.Errorf("read %s: %w", cfgPath, err)
	}
	var cfg struct {
		Listen string `json:"listen"`
		Token  string `json:"token"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return "", "", fmt.Errorf("parse %s: %w", cfgPath, err)
	}
	listen = cmp.Or(strings.TrimSpace(os.Getenv("PERSONA_LISTEN")), strings.TrimSpace(cfg.Listen), ":18660")
	return listen, cfg.Token, nil
}

func fetchHubTraces(ctx context.Context, baseURL, token, id string, limit int, includeNodes bool, transport http.RoundTripper) (assistantwire.TraceQueryResult, error) {
	path := "/api/v1/hub/traces"
	if id != "" {
		path += "/" + url.PathEscape(id)
	}
	q := url.Values{}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if includeNodes {
		q.Set("nodes", "1")
	}
	fullURL := strings.TrimRight(baseURL, "/") + path
	if encoded := q.Encode(); encoded != "" {
		fullURL += "?" + encoded
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return assistantwire.TraceQueryResult{}, err
	}
	req.Header = managerconf.CLIHubHeaders(req.URL.Path, token)
	client := &http.Client{Timeout: 8 * time.Second, Transport: transport}
	resp, err := client.Do(req)
	if err != nil {
		return assistantwire.TraceQueryResult{}, fmt.Errorf("query local hub traces: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return assistantwire.TraceQueryResult{}, errors.New("local hub does not support causal trace inspection yet (GET /api/v1/hub/traces returned 404)")
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return assistantwire.TraceQueryResult{}, fmt.Errorf("hub trace query failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var res assistantwire.TraceQueryResult
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&res); err != nil {
		return assistantwire.TraceQueryResult{}, fmt.Errorf("decode trace response: %w", err)
	}
	return res, nil
}

// FormatTraceResult renders a human-readable causal timeline and source status summary.
func FormatTraceResult(out io.Writer, res assistantwire.TraceQueryResult) {
	label := string(res.QueryID)
	if label == "" {
		label = "recent"
	}
	truncNote := ""
	if res.Truncated {
		truncNote = " (truncated)"
	}
	fmt.Fprintf(out, "Trace query: %s  spans=%d%s\n", label, len(res.Spans), truncNote)
	if len(res.Spans) == 0 {
		fmt.Fprintln(out, "  (no matching spans in ring buffer)")
	} else {
		depths := spanDepths(res.Spans)
		for i, s := range res.Spans {
			indent := strings.Repeat("  ", min(depths[i], 6))
			ts := s.StartedAt.UTC().Format("15:04:05.000")
			proc := string(s.Process)
			if s.Instance != "" {
				proc += ":" + s.Instance
			}
			op := s.Method
			if s.Component != "" {
				op = s.Component + "/" + op
			}
			status := string(s.Status)
			if s.ErrorCode != "" {
				status += ":" + string(s.ErrorCode)
			}
			traceShort := string(s.TraceID)
			if len(traceShort) > 8 {
				traceShort = traceShort[:8]
			}
			var linkText string
			if len(s.Links) > 0 {
				parts := make([]string, 0, len(s.Links))
				for _, l := range s.Links {
					lt := string(l.TraceID)
					if len(lt) > 8 {
						lt = lt[:8]
					}
					parts = append(parts, lt+":"+string(l.SpanID))
				}
				linkText = " links=[" + strings.Join(parts, ",") + "]"
			}
			fmt.Fprintf(out, "  %s %s%-22s %-32s %4dms %-10s trace=%s lineage=%s%s\n",
				ts, indent, proc, op, s.DurationMS, status, traceShort, string(s.LineageID), linkText)
		}
	}
	if len(res.Sources) > 0 {
		parts := make([]string, 0, len(res.Sources))
		for _, src := range res.Sources {
			entry := fmt.Sprintf("%s:%s=%s(%d)", src.Process, src.Instance, src.Outcome, src.SpanCount)
			if src.Detail != "" && src.Outcome != assistantwire.TraceSourceOK {
				entry += "[" + src.Detail + "]"
			}
			parts = append(parts, entry)
		}
		fmt.Fprintf(out, "Sources: %s\n", strings.Join(parts, ", "))
	}
}

func spanDepths(spans []assistantwire.TraceSpan) []int {
	byKey := make(map[string]int, len(spans))
	for i, s := range spans {
		byKey[string(s.TraceID)+":"+string(s.SpanID)] = i
	}
	depths := make([]int, len(spans))
	for i, s := range spans {
		d := 0
		cur := s
		for cur.ParentSpanID != "" && d < 6 {
			parentIdx, ok := byKey[string(cur.TraceID)+":"+string(cur.ParentSpanID)]
			if !ok || parentIdx == i {
				break
			}
			d++
			cur = spans[parentIdx]
		}
		depths[i] = d
	}
	return depths
}
