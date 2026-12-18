//persona:layer application
package secondopinion

import (
	"bytes"
	"context"
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

//go:embed manifest.json
var Manifest []byte

//go:embed locales prompts
var resources embed.FS

const (
	tool                         = "secondopinion_review"
	SecondOpinionBlockingFound   = "blocking_found"
	SecondOpinionNoBlockingFound = "no_blocking_found"
	FindingSeverityBlocking      = "blocking"
	FindingSeverityConcern       = "concern"
	FindingSeverityNote          = "note"
)

// errUnusableReply marks a model reply that is not a complete review (cut off at its output limit, or not the
// review JSON). The HTTP route answers it with 422 so the host can tell it from an unavailable reviewer (#34734).
var errUnusableReply = errors.New("reviewer reply is not a complete review")

type request struct {
	Kind         string   `json:"kind"`
	PlanID       string   `json:"plan_id,omitempty"`
	TodoID       string   `json:"todo_id,omitempty"`
	Focus        string   `json:"focus,omitempty"`
	ContextFiles []string `json:"context_files,omitempty"`
	ForceRefresh bool     `json:"force_refresh,omitempty"`
}

func (input request) valid() bool {
	return len(input.ContextFiles) <= 8 && (input.Kind == "plan" && input.PlanID != "" && input.TodoID == "" || input.Kind == "decision" && input.TodoID != "" && input.PlanID == "")
}

type quota struct {
	Used     int       `json:"used"`
	Limit    int       `json:"limit"`
	ResetsAt time.Time `json:"resets_at"`
}

type response struct {
	OpinionID      string                   `json:"opinion_id"`
	Kind           string                   `json:"kind"`
	PlanID         string                   `json:"plan_id,omitempty"`
	TodoID         string                   `json:"todo_id,omitempty"`
	Outcome        string                   `json:"outcome"`
	Summary        string                   `json:"summary"`
	Findings       []finding                `json:"findings"`
	UncoveredScope []string                 `json:"uncovered_scope"`
	ContentHash    string                   `json:"content_hash"`
	ReportMarkdown string                   `json:"report_markdown"`
	Provider       string                   `json:"provider"`
	Model          string                   `json:"model"`
	Cached         bool                     `json:"cached"`
	AdvisoryOnly   bool                     `json:"advisory_only"`
	ContextFiles   []wire.ReviewFileReceipt `json:"context_files,omitempty"`
	Quota          quota                    `json:"quota"`
}

func (input request) report(result wire.ReviewRunResult, lang string) (response, error) {
	if string(result.Snapshot.Kind) != input.Kind || result.Snapshot.ContentHash == "" {
		return response{}, errors.New("incomplete review")
	}
	if result.Truncated {
		return response{}, fmt.Errorf("%w: reply reached its output limit", errUnusableReply)
	}
	outcome, summary, findings, uncovered, err := parseModelReview(result.Text, lang)
	if err != nil {
		return response{}, fmt.Errorf("%w: %w", errUnusableReply, err)
	}
	var id [12]byte
	rand.Read(id[:])
	return response{
		OpinionID: "so_" + hex.EncodeToString(id[:]), Kind: input.Kind, PlanID: input.PlanID, TodoID: input.TodoID,
		Outcome: outcome, Summary: summary, Findings: findings, UncoveredScope: uncovered, AdvisoryOnly: true,
		ContentHash: result.Snapshot.ContentHash, ContextFiles: result.Snapshot.Files, Provider: result.Provider, Model: result.Model,
		Quota:          quota{result.Used, result.Limit, result.ResetsAt},
		ReportMarkdown: renderReportMarkdown(outcome, summary, findings, uncovered, result.Snapshot.Files, result.Provider, result.Model, lang),
	}, nil
}

type service struct {
	hub  *ext.Hub
	lang string
}

func (svc *service) call(ctx context.Context, call wire.MCPToolCallParams) (wire.MCPToolCallResult, error) {
	var input request
	decoder := json.NewDecoder(bytes.NewReader(call.Args))
	decoder.DisallowUnknownFields()
	if call.Contribution != tool || decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF || !input.valid() {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "invalid_params", Message: "invalid review request"}
	}
	if call.ReviewTicket == "" || svc.hub == nil {
		return wire.MCPToolCallResult{}, &ext.Error{Code: "permission_denied", Message: "review requires a live, authorized request"}
	}
	lang := svc.lang
	if info, err := svc.hub.RuntimeInfo(ctx); err == nil {
		lang = language(info.Locale)
	}
	instructions := buildSystemPrompt(input.Kind, lang)
	result, err := svc.hub.RunReview(ctx, wire.ReviewRunParams{Ticket: call.ReviewTicket, Instructions: instructions, MaxOutputTokens: 16384})
	if err != nil {
		return wire.MCPToolCallResult{}, err
	}
	report, err := input.report(result, lang)
	if err != nil {
		return wire.MCPToolCallResult{}, err
	}
	raw, err := json.Marshal(report)
	return wire.MCPToolCallResult{Text: string(raw)}, err
}

func Program() ext.Program {
	svc := new(service)
	return ext.Program{ID: "second-opinion", Version: "1.0.0", Manifest: Manifest, HTTP: routes(),
		Init: func(_ context.Context, init *ext.Init, hub *ext.Hub) (map[string]any, error) {
			svc.hub, svc.lang = hub, language(init.Hub.Locale)
			return nil, nil
		},
		Namespaces: map[string]ext.Handler{ext.MCPToolsNamespace: ext.Methods{"call": ext.Method(svc.call)}.For(tool)},
	}
}

func Run(ctx context.Context, _ string) error {
	if len(os.Args) > 1 && os.Args[1] == "manifest" {
		_, err := os.Stdout.Write(Manifest)
		return err
	}
	socket := ext.Env().Socket
	if socket == "" {
		return errors.New("missing extension HTTP socket")
	}
	program := Program()
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	serveHTTP, err := ext.BindHTTP(ctx, socket, program.HTTP)
	if err != nil {
		return err
	}
	httpDone := make(chan error, 1)
	go func() {
		httpDone <- serveHTTP()
		stop()
	}()
	rpcDone := make(chan error, 1)
	go func() { rpcDone <- ext.Serve(ctx, os.Stdin, os.Stdout, program) }()
	select {
	case <-ctx.Done():
	case err = <-rpcDone:
		if errors.Is(err, io.EOF) {
			err = nil
		}
	}
	stop()
	return errors.Join(err, <-httpDone)
}
