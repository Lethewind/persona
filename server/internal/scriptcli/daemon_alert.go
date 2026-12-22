package scriptcli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	daemonAlertCallTimeout = 120 * time.Second
	daemonAlertStdinMax    = 64 << 10 // read guard; the rune limit below is the contract
	daemonAlertBodyMost    = 4000
	daemonAlertUsage       = "scriptcli-daemon_alert.usage"
)

// DaemonAlert runs `personad daemon-alert` and returns its exit code.
func DaemonAlert(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return Default().DaemonAlert(ctx, args, stdin, stdout, stderr)
}

// DaemonAlert posts one bounded observation to an allowlisted active direction supervisor through the local
// node.sock. --body - reads untrusted alert text or JSON from stdin so it need not appear in process arguments.
func (r Runner) DaemonAlert(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	lang := i18n.Terminal()
	fs := newFlags("daemon-alert")
	key := fs.String("key", "", "")
	title := fs.String("title", "", "")
	severity := fs.String("severity", "", "")
	source := fs.String("source", "", "")
	body := fs.String("body", "", "")
	state := fs.String("state", "", "")
	pos, err := split(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(stdout, i18n.T(lang, daemonAlertUsage))
		return ExitOK
	}
	if err != nil {
		return daemonAlertUsageError(stderr, lang, "invalid_flags", i18n.Args{"reason": err.Error()})
	}
	if len(pos) != 1 || strings.TrimSpace(pos[0]) == "" {
		return daemonAlertUsageError(stderr, lang, "id_required", nil)
	}
	if strings.TrimSpace(*key) == "" {
		return daemonAlertUsageError(stderr, lang, "key_required", nil)
	}
	if strings.TrimSpace(*title) == "" {
		return daemonAlertUsageError(stderr, lang, "title_required", nil)
	}
	if *severity != "" && *severity != "warning" && *severity != "critical" {
		return daemonAlertUsageError(stderr, lang, "severity_invalid", nil)
	}
	alertBody := *body
	if alertBody == "-" {
		if stdin == nil {
			return daemonAlertUsageError(stderr, lang, "body_required", nil)
		}
		raw, readErr := io.ReadAll(io.LimitReader(stdin, daemonAlertStdinMax+1))
		if readErr != nil {
			fmt.Fprintf(stderr, "personad daemon-alert: %v\n", readErr)
			return ExitUsage
		}
		if len(raw) > daemonAlertStdinMax {
			return daemonAlertUsageError(stderr, lang, "body_too_long", nil)
		}
		alertBody = string(raw)
	}
	if !utf8.ValidString(alertBody) {
		return daemonAlertUsageError(stderr, lang, "body_invalid_utf8", nil)
	}
	if utf8.RuneCountInString(strings.TrimSpace(alertBody)) > daemonAlertBodyMost {
		return daemonAlertUsageError(stderr, lang, "body_too_long", nil)
	}
	req := assistantwire.DaemonAlertRequest{
		ConversationID: wireids.ConversationID(strings.TrimSpace(pos[0])),
		Key:            strings.TrimSpace(*key),
		Title:          strings.TrimSpace(*title),
		Severity:       strings.TrimSpace(*severity),
		Source:         strings.TrimSpace(*source),
		Body:           alertBody,
		State:          strings.TrimSpace(*state),
	}
	parent := ctx
	callCtx, cancel := context.WithTimeout(ctx, daemonAlertCallTimeout)
	defer cancel()
	rep, err := nodeclient.DaemonAlertNode(callCtx, r.Dial, req)
	if parent.Err() != nil {
		return ExitInterrupted
	}
	if err != nil {
		why := err.Error()
		if errors.Is(err, nodeclient.ErrNoNode) {
			why = i18n.T(lang, "scriptcli-notify.no_node")
		}
		fmt.Fprintf(stderr, "personad daemon-alert: %s\n", why)
		return ExitUnreachable
	}
	switch rep.Status {
	case assistantwire.DaemonAlertDelivered, assistantwire.DaemonAlertQueued,
		assistantwire.DaemonAlertReplaced, assistantwire.DaemonAlertDeduplicated:
		out, marshalErr := json.Marshal(struct {
			Status         assistantwire.DaemonAlertStatus `json:"status"`
			ConversationID wireids.ConversationID          `json:"conversation_id"`
			QueuedCount    int                             `json:"queued_count,omitempty"`
			Deduplicated   bool                            `json:"deduplicated,omitempty"`
		}{rep.Status, rep.ConversationID, rep.QueuedCount, rep.Deduplicated})
		if marshalErr != nil {
			fmt.Fprintf(stderr, "personad daemon-alert: %v\n", marshalErr)
			return ExitDenied
		}
		_, _ = stdout.Write(append(out, '\n'))
		return ExitOK
	case assistantwire.DaemonAlertInvalid:
		daemonAlertReplyError(stderr, rep)
		return ExitUsage
	case assistantwire.DaemonAlertUnavailable:
		daemonAlertReplyError(stderr, rep)
		return ExitUnreachable
	default: // failed and rate_limited are rejections, not usage errors.
		daemonAlertReplyError(stderr, rep)
		return ExitDenied
	}
}

func daemonAlertUsageError(stderr io.Writer, lang i18n.Lang, message string, args i18n.Args) int {
	fmt.Fprintf(stderr, "personad daemon-alert: %s\n%s\n",
		i18n.T(lang, "scriptcli-daemon_alert."+message, args), i18n.T(lang, daemonAlertUsage))
	return ExitUsage
}

func daemonAlertReplyError(stderr io.Writer, rep assistantwire.DaemonAlertReply) {
	why := rep.Reason
	if why == "" {
		why = string(rep.Status)
	}
	if rep.Code != "" {
		fmt.Fprintf(stderr, "personad daemon-alert: %s (%s)", why, rep.Code)
	} else {
		fmt.Fprintf(stderr, "personad daemon-alert: %s", why)
	}
	if rep.RetryAfter > 0 {
		fmt.Fprintf(stderr, " retry_after=%ds", rep.RetryAfter)
	}
	fmt.Fprintln(stderr)
}
