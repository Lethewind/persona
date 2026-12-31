// Command voicelint runs deterministic outbound entity presentation scanning and golden corpus self-tests.
//
//persona:layer application
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/voicelint"
)

type cliScanResult struct {
	Lang         proto.VoiceLintLang          `json:"lang"`
	Observations []proto.VoiceLintObservation `json:"observations"`
	Count        int                          `json:"count"`
	Clean        bool                         `json:"clean"`
}

type cliSelfTestResult struct {
	Pass  bool   `json:"pass"`
	Cases int    `json:"cases"`
	Msg   string `json:"msg,omitempty"`
}

type cliRatioWarning struct {
	Operator    string `json:"operator"`
	Claimed     string `json:"claimed"`
	Actual      string `json:"actual"`
	Numerator   string `json:"numerator"`
	Denominator string `json:"denominator"`
}

type cliPrepareMarkdownResult struct {
	Text                string            `json:"text"`
	Changed             bool              `json:"changed"`
	TildeRangeFixes     int               `json:"tilde_range_fixes"`
	DupPunctFixes       int               `json:"dup_punct_fixes"`
	RatioChecked        int               `json:"ratio_checked"`
	RatioWarnings       []cliRatioWarning `json:"ratio_warnings"`
	UnescapedTildePairs int               `json:"unescaped_tilde_pairs"`
	FixCodes            []string          `json:"fix_codes"`
	WarningCodes        []string          `json:"warning_codes"`
}

type cliRatioCheckResult struct {
	CheckedCount int               `json:"checked_count"`
	HitCount     int               `json:"hit_count"`
	Clean        bool              `json:"clean"`
	Warnings     []cliRatioWarning `json:"warnings"`
}

type cliReadbackWarning struct {
	Code        string `json:"code"`
	LocalCount  int    `json:"local_count"`
	RemoteCount int    `json:"remote_count"`
	Missing     int    `json:"missing"`
}

type cliReadbackResult struct {
	OK           bool                 `json:"ok"`
	WarningCount int                  `json:"warning_count"`
	WarningCodes []string             `json:"warning_codes"`
	Warnings     []cliReadbackWarning `json:"warnings"`
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// checkedOutput stops at the first failed write, even for multi-line reports.
type checkedOutput struct {
	dst io.Writer
	err error
}

func (w *checkedOutput) Write(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	n, err := w.dst.Write(p)
	return w.record(n, len(p), err)
}

// Preserve the string write path for large Markdown documents.
func (w *checkedOutput) WriteString(s string) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	n, err := io.WriteString(w.dst, s)
	return w.record(n, len(s), err)
}

func (w *checkedOutput) record(n, want int, err error) (int, error) {
	if n < want && err == nil {
		err = io.ErrShortWrite
	}
	w.err = err
	return n, err
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	out := &checkedOutput{dst: stdout}
	code := runCLI(args, stdin, out, stderr)
	if out.err != nil {
		fmt.Fprintf(stderr, "voicelint: write stdout: %v\n", out.err)
		return 1
	}
	return code
}

func runCLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("voicelint", flag.ContinueOnError)
	fs.SetOutput(stderr)

	selftest := fs.Bool("selftest", false, "run embedded golden entity-scanner selftest corpus")
	prepareMD := fs.Bool("prepare-markdown", false, "normalize Markdown tilde ranges and duplicate punctuation with non-blocking checks")
	checkRatios := fs.Bool("check-ratios", false, "run exact rational ratio-threshold self-consistency checks")
	verifyReadback := fs.Bool("verify-readback", false, "verify local Markdown against remote read-back content (--remote)")
	remotePath := fs.String("remote", "", "path to remote read-back content file (for --verify-readback)")
	remoteFormat := fs.String("remote-format", voicelint.ReadbackFormatMarkdown, "format of --remote content: xml or markdown")
	title := fs.String("title", "", "optional external document title to ignore a matching leading H1 during --verify-readback")
	strict := fs.Bool("strict", false, "exit 1 when warnings or mismatches are found in markdown/ratio/readback modes")
	filePath := fs.String("file", "", "read input text from file path")
	useStdin := fs.Bool("stdin", false, "read input text from stdin (default when neither --file nor --selftest is set)")
	jsonOut := fs.Bool("json", false, "emit structured JSON output")
	audience := fs.String("audience", "", "target audience (im, doc, code_review, email)")
	autolinks := fs.String("autolinks", "", "comma-separated connector autolink prefixes (for example !,#)")
	handlePrefixes := fs.String("handle-prefixes", "", "comma-separated connector handle prefixes (for example ch_,usr_)")
	humanRefs := fs.String("human-refs", "", "comma-separated human-originated refs to exempt")
	failOnHits := fs.Bool("fail-on-hits", false, "exit 2 when observations > 0 (default exits 0)")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 1
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "voicelint: unexpected positional arguments: %s\n", strings.Join(fs.Args(), " "))
		return 1
	}

	var fileSet, stdinSet, remoteSet, remoteFormatSet, titleSet bool
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "file":
			fileSet = true
		case "stdin":
			stdinSet = true
		case "remote":
			remoteSet = true
		case "remote-format":
			remoteFormatSet = true
		case "title":
			titleSet = true
		}
	})

	modeCount := 0
	for _, m := range []bool{*selftest, *prepareMD, *checkRatios, *verifyReadback} {
		if m {
			modeCount++
		}
	}
	if modeCount > 1 {
		fmt.Fprintln(stderr, "voicelint: --selftest, --prepare-markdown, --check-ratios, and --verify-readback are mutually exclusive")
		return 1
	}
	if !*verifyReadback && (remoteSet || remoteFormatSet || titleSet) {
		fmt.Fprintln(stderr, "voicelint: --remote, --remote-format, and --title require --verify-readback")
		return 1
	}

	if *selftest {
		if fileSet || stdinSet {
			fmt.Fprintln(stderr, "voicelint: --selftest cannot be combined with --file or --stdin")
			return 1
		}
		return runSelfTest(*jsonOut, stdout, stderr)
	}
	if fileSet && strings.TrimSpace(*filePath) == "" {
		fmt.Fprintln(stderr, "voicelint: --file path cannot be empty")
		return 1
	}
	if fileSet && *useStdin {
		fmt.Fprintln(stderr, "voicelint: --file and --stdin cannot be used together")
		return 1
	}

	var normalizedRemoteFormat string
	if *verifyReadback {
		if strings.TrimSpace(*remotePath) == "" {
			fmt.Fprintln(stderr, "voicelint: --verify-readback requires a non-empty --remote path")
			return 1
		}
		normalizedRemoteFormat = strings.ToLower(strings.TrimSpace(*remoteFormat))
		if normalizedRemoteFormat != voicelint.ReadbackFormatMarkdown && normalizedRemoteFormat != voicelint.ReadbackFormatXML {
			fmt.Fprintf(stderr, "voicelint: invalid --remote-format %q (want markdown or xml)\n", *remoteFormat)
			return 1
		}
	}

	var raw []byte
	var err error
	if *filePath != "" {
		raw, err = os.ReadFile(*filePath)
		if err != nil {
			fmt.Fprintf(stderr, "voicelint: read %s: %v\n", *filePath, err)
			return 1
		}
	} else {
		raw, err = io.ReadAll(stdin)
		if err != nil {
			fmt.Fprintf(stderr, "voicelint: read stdin: %v\n", err)
			return 1
		}
	}

	text := string(raw)
	if *prepareMD {
		return runPrepareMarkdown(text, *jsonOut, *strict, stdout, stderr)
	}
	if *checkRatios {
		return runCheckRatios(text, *jsonOut, *strict, stdout, stderr)
	}
	if *verifyReadback {
		remoteRaw, rErr := os.ReadFile(*remotePath)
		if rErr != nil {
			fmt.Fprintf(stderr, "voicelint: read remote %s: %v\n", *remotePath, rErr)
			return 1
		}
		return runVerifyReadback(text, string(remoteRaw), normalizedRemoteFormat, *title, *jsonOut, *strict, stdout, stderr)
	}

	var opts []voicelint.EntityOption
	if a := strings.TrimSpace(*audience); a != "" {
		opts = append(opts, voicelint.WithEntityAudience(a))
	}
	if list := splitCSV(*autolinks); len(list) > 0 {
		opts = append(opts, voicelint.WithAutolinks(list))
	}
	if list := splitCSV(*handlePrefixes); len(list) > 0 {
		opts = append(opts, voicelint.WithHandlePrefixes(list))
	}
	if list := splitCSV(*humanRefs); len(list) > 0 {
		opts = append(opts, voicelint.WithHumanRefs(list))
	}

	obs := voicelint.ScanEntityIDs(text, opts...)
	lang := voicelint.DetectLanguage(text)
	total := 0
	for _, o := range obs {
		total += o.Count
	}

	if *jsonOut {
		if obs == nil {
			obs = []proto.VoiceLintObservation{}
		}
		enc, err := json.Marshal(cliScanResult{
			Lang:         lang,
			Observations: obs,
			Count:        total,
			Clean:        total == 0,
		})
		if err != nil {
			fmt.Fprintf(stderr, "voicelint: encode json: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, string(enc))
	} else if total == 0 {
		fmt.Fprintf(stdout, "CLEAN (0 observations, lang=%s)\n", lang)
	} else {
		fmt.Fprintf(stdout, "OBSERVATIONS (%d total, lang=%s)\n", total, lang)
		for _, o := range obs {
			fmt.Fprintf(stdout, "  %s: %d\n", o.Code, o.Count)
		}
	}

	if *failOnHits && total > 0 {
		return 2
	}
	return 0
}

func runSelfTest(jsonOut bool, stdout, stderr io.Writer) int {
	count := voicelint.SelfTestCount()
	err := voicelint.SelfTest()
	if jsonOut {
		res := cliSelfTestResult{Pass: err == nil, Cases: count}
		if err != nil {
			res.Msg = err.Error()
		}
		enc, mErr := json.Marshal(res)
		if mErr != nil {
			fmt.Fprintf(stderr, "voicelint: encode json: %v\n", mErr)
			return 1
		}
		fmt.Fprintln(stdout, string(enc))
		if err != nil {
			return 1
		}
		return 0
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintf(stdout, "voicelint selftest: PASS (%d cases)\n", count)
	return 0
}

func toCLIRatioWarnings(in []voicelint.RatioWarning) []cliRatioWarning {
	out := make([]cliRatioWarning, 0, len(in))
	for _, w := range in {
		out = append(out, cliRatioWarning{
			Operator:    w.Operator(),
			Claimed:     w.Claimed(),
			Actual:      w.Actual(),
			Numerator:   w.Numerator(),
			Denominator: w.Denominator(),
		})
	}
	return out
}

func nonNilStrings(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

func runPrepareMarkdown(text string, jsonOut, strict bool, stdout, stderr io.Writer) int {
	res := voicelint.PrepareMarkdown(text)
	if jsonOut {
		enc, err := json.Marshal(cliPrepareMarkdownResult{
			Text:                res.Text(),
			Changed:             res.Changed(),
			TildeRangeFixes:     res.TildeRangeFixes(),
			DupPunctFixes:       res.DupPunctFixes(),
			RatioChecked:        res.RatioChecked(),
			RatioWarnings:       toCLIRatioWarnings(res.RatioWarnings()),
			UnescapedTildePairs: res.UnescapedTildePairs(),
			FixCodes:            nonNilStrings(res.FixCodes()),
			WarningCodes:        nonNilStrings(res.WarningCodes()),
		})
		if err != nil {
			fmt.Fprintf(stderr, "voicelint: encode json: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, string(enc))
	} else {
		_, _ = io.WriteString(stdout, res.Text())
	}
	if strict && len(res.WarningCodes()) > 0 {
		return 1
	}
	return 0
}

func runCheckRatios(text string, jsonOut, strict bool, stdout, stderr io.Writer) int {
	res := voicelint.CheckRatioThresholds(text)
	warnings := res.Warnings()
	if jsonOut {
		enc, err := json.Marshal(cliRatioCheckResult{
			CheckedCount: res.CheckedCount(),
			HitCount:     res.HitCount(),
			Clean:        res.HitCount() == 0,
			Warnings:     toCLIRatioWarnings(warnings),
		})
		if err != nil {
			fmt.Fprintf(stderr, "voicelint: encode json: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, string(enc))
	} else if res.HitCount() == 0 {
		fmt.Fprintf(stdout, "CLEAN (0 ratio mismatches, checked=%d)\n", res.CheckedCount())
	} else {
		fmt.Fprintf(stdout, "WARNINGS (%d ratio mismatches, checked=%d)\n", res.HitCount(), res.CheckedCount())
		for _, w := range warnings {
			fmt.Fprintf(stdout, "  %s: %s/%s (%s%%) fails %s %s%%\n",
				voicelint.WarningCodeRatioThresholdMismatch,
				w.Numerator(), w.Denominator(), w.Actual(), w.Operator(), w.Claimed())
		}
	}
	if strict && res.HitCount() > 0 {
		return 1
	}
	return 0
}

func runVerifyReadback(localMD, remoteContent, format, title string, jsonOut, strict bool, stdout, stderr io.Writer) int {
	var opts []voicelint.ReadbackOption
	if title != "" {
		opts = append(opts, voicelint.WithReadbackTitle(title))
	}
	res, err := voicelint.VerifyReadback(localMD, remoteContent, format, opts...)
	if err != nil {
		fmt.Fprintf(stderr, "voicelint: %v\n", err)
		return 1
	}
	warnings := res.Warnings()
	if jsonOut {
		cliWarns := make([]cliReadbackWarning, 0, len(warnings))
		for _, w := range warnings {
			cliWarns = append(cliWarns, cliReadbackWarning{
				Code:        w.Code(),
				LocalCount:  w.LocalCount(),
				RemoteCount: w.RemoteCount(),
				Missing:     w.Missing(),
			})
		}
		enc, err := json.Marshal(cliReadbackResult{
			OK:           res.OK(),
			WarningCount: res.WarningCount(),
			WarningCodes: nonNilStrings(res.WarningCodes()),
			Warnings:     cliWarns,
		})
		if err != nil {
			fmt.Fprintf(stderr, "voicelint: encode json: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, string(enc))
	} else if res.OK() {
		fmt.Fprintln(stdout, "OK (0 readback warnings)")
	} else {
		fmt.Fprintf(stdout, "WARNINGS (%d readback warnings)\n", res.WarningCount())
		for _, w := range warnings {
			fmt.Fprintf(stdout, "  %s: local=%d remote=%d missing=%d\n",
				w.Code(), w.LocalCount(), w.RemoteCount(), w.Missing())
		}
	}
	if strict && !res.OK() {
		return 1
	}
	return 0
}

func splitCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}
