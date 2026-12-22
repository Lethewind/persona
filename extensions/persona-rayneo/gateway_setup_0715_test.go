package main

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func setup0715(t *testing.T, secret *string, network []string) (*importer, *gatewayHub, int64) {
	t.Helper()
	start := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	cfg := config{Gateway: true, GatewayPeriodic: true, GatewaySince: start.Format(time.RFC3339)}
	secrets := map[string]string{}
	if secret != nil {
		secrets["gateway_token"] = *secret
	}
	in := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:    encode(cfg),
		Hub:       wire.HubInfo{ExtensionPoints: map[string]int{"ui": previewMinUI}},
		Extension: &wire.ExtensionInfo{DataDir: t.TempDir()},
		Granted:   wire.Permissions{Network: network, Hub: []string{"kb.write"}},
		Secrets:   secrets,
		Active:    map[string][]string{"ui": {"rayneo", "journal"}, "schedules": {"sync", "gateway"}},
	}}
	var s importer
	if _, e := s.initialize(t.Context(), in, nil); e != nil {
		t.Fatal(e)
	}
	_, h := fixture(t)
	s.host = h
	return &s, &gatewayHub{testHub: h}, start.UnixMilli()
}

func gatewayNoteForTest(t *testing.T, s *importer) string {
	t.Helper()
	v, err := s.render(t.Context(), previewReq("", previewOwnerID, "Asia/Shanghai", previewMinUI))
	if err != nil || wire.CheckView(v) != nil {
		t.Fatalf("render failed: %v", err)
	}
	for _, sec := range v.Sections {
		if sec.Title == "记忆传送门" {
			for _, item := range sec.Items {
				if item.Text != "" {
					return item.Text
				}
			}
		}
	}
	t.Fatal("gateway section note missing")
	return ""
}

func scheduleGatewayErr(s *importer) *ext.Error {
	_, err := s.gatewayScheduled(context.Background(), nil, wire.ScheduleRunParams{})
	if err == nil {
		return nil
	}
	if e, ok := err.(*ext.Error); ok {
		return e
	}
	return &ext.Error{Message: err.Error()}
}

func TestGatewaySetup0715DiagnosticsSeparateFourBranches(t *testing.T) {
	syn := "SYNTH_SECRET_9f8e7d6c5b4a37"
	lenText := strconv.Itoa(len(syn))
	unsupported := "Authorization: Basic " + syn
	empty := ""
	missingPtr := (*string)(nil)
	cases := []struct {
		name        string
		secret      *string
		network     []string
		wantCode    string
		wantMessage string
		noProxy     bool
		forbidden   []string
	}{
		{"missing", missingPtr, []string{gatewayHost}, gatewayCredentialMissingCode, gatewayMissingMessage, false, []string{syn, lenText}},
		{"empty", &empty, []string{gatewayHost}, gatewayCredentialMissingCode, gatewayMissingMessage, false, []string{syn, lenText}},
		{"format", &unsupported, []string{gatewayHost}, gatewayCredentialFormatCode, gatewayFormatMessage, false, []string{syn, lenText, "Basic", "Authorization", "Bearer"}},
		{"grant", stringPtr("raw-synthetic-token"), nil, gatewayNetworkGrantCode, gatewayGrantMessage, false, []string{"raw-synthetic-token", lenText}},
		{"proxy", stringPtr("raw-synthetic-token"), []string{gatewayHost}, gatewayProxyMissingCode, gatewayProxyMessage, true, []string{"raw-synthetic-token", lenText}},
	}
	seenMessages := map[string]string{}
	seenCodes := map[string]string{}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := setup0715(t, tc.secret, tc.network)
			if tc.noProxy {
				if s.portal.client == nil || s.portal.raw == nil {
					t.Fatal("valid raw credential did not construct client before proxy branch")
				}
				s.portal.noProxy = true
			} else {
				// Isolate the credential/grant branch from the test sandbox's
				// absent host proxy.
				s.portal.noProxy = false
				if s.portal.client != nil {
					t.Fatal("branch unexpectedly constructed a client")
				}
			}
			note := gatewayNoteForTest(t, s)
			if note != tc.wantMessage && !strings.Contains(note, tc.wantMessage) {
				t.Fatalf("UI note %q, want %q", note, tc.wantMessage)
			}
			if prev, ok := seenMessages[tc.wantMessage]; ok && prev != tc.wantCode {
				t.Fatalf("UI message collides with %s", prev)
			}
			seenMessages[tc.wantMessage] = tc.wantCode
			for _, bad := range tc.forbidden {
				if strings.Contains(note, bad) {
					t.Fatalf("UI note leaked %q: %q", bad, note)
				}
			}
			// Schedule error must carry the same distinct fixed classification.
			err := scheduleGatewayErr(s)
			if err == nil || err.Code != tc.wantCode || err.Message != tc.wantMessage {
				t.Fatalf("schedule error %+v, want code=%q msg=%q", err, tc.wantCode, tc.wantMessage)
			}
			if prev, ok := seenCodes[tc.wantCode]; ok && prev != tc.wantMessage {
				t.Fatalf("schedule code collides with %s", prev)
			}
			seenCodes[tc.wantCode] = tc.wantMessage
			for _, bad := range tc.forbidden {
				if strings.Contains(err.Code, bad) || strings.Contains(err.Message, bad) {
					t.Fatalf("schedule error leaked %q: %+v", bad, err)
				}
			}
			// No data directory health state is written by setup failures.
			if files, e := readDirNames(s.dir); e != nil || len(files) != 0 {
				t.Fatalf("setup failure wrote data dir: %v %v", files, e)
			}
			// Preview/preflight surface the same separation without any upstream call.
			toast, actionErr := s.action(t.Context(), previewReq("gateway_preflight", previewOwnerID, "Asia/Shanghai", previewMinUI))
			if actionErr != nil || toast == nil || toast.Toast == "" {
				t.Fatalf("preflight failed: %v %+v", actionErr, toast)
			}
			switch tc.name {
			case "missing", "empty":
				if toast.Toast != "网络预检："+previewText(previewMissing) {
					t.Fatalf("preflight toast %q", toast.Toast)
				}
			case "format":
				if toast.Toast != "网络预检："+previewText(previewCredFormat) {
					t.Fatalf("preflight toast %q", toast.Toast)
				}
			case "grant":
				if toast.Toast != "网络预检："+previewText(previewGrant) {
					t.Fatalf("preflight toast %q", toast.Toast)
				}
			case "proxy":
				if toast.Toast != "网络预检："+previewText(previewProxy) {
					t.Fatalf("preflight toast %q", toast.Toast)
				}
			}
			for _, bad := range tc.forbidden {
				if strings.Contains(toast.Toast, bad) {
					t.Fatalf("preflight toast leaked %q: %q", bad, toast.Toast)
				}
			}
		})
	}
	// Preview texts remain distinct for all diagnostic statuses.
	seen := map[string]bool{}
	for _, code := range []previewCode{previewMissing, previewCredFormat, previewGrant, previewProxy, previewDNS, previewFormat, previewOK, previewEmpty} {
		text := previewText(code)
		if seen[text] {
			t.Fatalf("preview text collision: %s", text)
		}
		seen[text] = true
	}
}

func stringPtr(s string) *string { return &s }

func readDirNames(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		out = append(out, entry.Name())
	}
	return out, nil
}

func TestGatewaySetup0715SupportedWrappersInitialize(t *testing.T) {
	const raw = "synthetic-raw-token_123.abc+/="
	forms := []string{
		raw,
		"Bearer " + raw,
		"Authorization: Bearer " + raw,
		`{"token":"` + raw + `","url":"` + gatewayEndpoint + `"}`,
		`{"headers":{"Authorization":"Bearer ` + raw + `"},"url":"` + gatewayEndpoint + `"}`,
		`{"mcpServers":{"rayneo":{"url":"` + gatewayEndpoint + `","headers":{"Authorization":"Bearer ` + raw + `"}}}}`,
	}
	for i, form := range forms {
		secret := form
		s, _, since := setup0715(t, &secret, []string{gatewayHost})
		if s.portal.client == nil || s.portal.raw == nil || s.portal.credential != gatewayCredentialOK {
			t.Fatalf("form %d did not initialize client", i)
		}
		if s.portal.since != since {
			t.Fatalf("form %d since mismatch", i)
		}
		// Once a valid client exists the proxy branch is the only remaining setup gate.
		s.portal.noProxy = true
		if code, msg := s.gatewaySetup(false); code != "" || msg != "" {
			t.Fatalf("form %d unexpected setup error %q %q", i, code, msg)
		}
		note := gatewayNoteForTest(t, s)
		if note != gatewayProxyMessage {
			t.Fatalf("form %d note %q", i, note)
		}
		for _, bad := range []string{raw, form, strconv.Itoa(len(form))} {
			if strings.Contains(note, bad) {
				t.Fatalf("form %d UI leaked %q", i, bad)
			}
		}
		s.portal.noProxy = false
		if s.previewReady(previewReq("", previewOwnerID, "Asia/Shanghai", previewMinUI)) != true {
			t.Fatalf("form %d preview not ready", i)
		}
		if code := s.previewGate(); code != "" {
			t.Fatalf("form %d preview gate %s", i, code)
		}
	}
}
