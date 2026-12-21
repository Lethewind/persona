package hub

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

// `personad hub admin …` CLI core moved to hub/httpauth/admin_cli.go. The root keeps the public AdminCommand entry
// (hubcli calls it) and the lowercase adminAccessCommand the white-box test calls, binding the root Config loader
// and dataDir seam.

const adminUsage = httpauth.AdminUsage

// errHubNotRunning stays the root sentinel peer/bustokens callers and errors.Is use; it is the same value the
// httpauth loopback POST returns.
var errHubNotRunning = httpauth.ErrHubNotRunning

func adminHelpAsked(args []string) bool { return httpauth.AdminCommandHelpAsked(args) }

// adminCLIDeps builds the package CLI seams against the root config loader. The default listen is :18660; a
// missing/unreadable hub.json is returned for the commands to wrap in their localized cliError, and a decode error is
// surfaced too so reset-password stays strict while setup-code keeps its best-effort read; access ignores both.
func adminCLIDeps() httpauth.CLIDeps {
	return httpauth.CLIDeps{
		DataDir: dataDir,
		LoadConfig: func(dir string) (httpauth.CLIConfig, error) {
			cfg := &Config{Listen: ":18660", dir: dir}
			b, err := os.ReadFile(dir + "/hub.json")
			if err != nil {
				return httpauth.CLIConfig{Listen: ":18660"}, err
			}
			decodeErr := json.Unmarshal(b, cfg)
			cfg.applyEnv()
			out := httpauth.CLIConfig{Listen: cfg.Listen, Token: cfg.Token, DatabaseURL: cfg.DatabaseURL, PublicTLSListen: cfg.Public.TLSListen}
			return out, decodeErr
		},
	}
}

// AdminCommand runs `personad hub admin <args>`.
func AdminCommand(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	return httpauth.AdminCommand(ctx, args, stdin, stdout, stderr, adminCLIDeps())
}

// adminAccessCommand keeps the original root signature used by admin_test.go.
func adminAccessCommand(ctx context.Context, dir string, args []string, stdout, stderr io.Writer) error {
	return httpauth.AdminAccessCommand(ctx, dir, args, stdout, stderr, adminCLIDeps())
}

func adminSetupCode(ctx context.Context, dir string, stdout io.Writer) error {
	return httpauth.AdminSetupCode(ctx, dir, stdout, adminCLIDeps())
}

func adminResetPassword(ctx context.Context, dir string, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	return httpauth.AdminResetPassword(ctx, dir, args, stdin, stdout, stderr, adminCLIDeps())
}

func notifyAdminReload(ctx context.Context, cfg *Config) error {
	return httpauth.NotifyAdminReload(ctx, httpauth.CLIConfig{Listen: cfg.Listen, Token: cfg.Token})
}

func adminLoopbackPost(ctx context.Context, cfg *Config, path string) (*http.Response, error) {
	return httpauth.LoopbackPost(ctx, httpauth.CLIConfig{Listen: cfg.Listen, Token: cfg.Token}, path)
}
