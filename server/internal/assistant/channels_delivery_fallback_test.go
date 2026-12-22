package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/proto"
)

// A channel pick may fall back during validation. After a request reaches the
// node, even a model error is not proof that the first turn was never started.
func TestChannelStartPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, launcher, wantModel, deviceError string
	}{
		{"unavailable pick uses the default", "absent-launcher", "default-model", ""},
		{"valid pick wins", "claude", "selected-model", ""},
		{"issued model error is final", "claude", "selected-model", "404 model unavailable"},
		{"issued quota error is final", "claude", "selected-model", "429 account quota exhausted"},
		{"failed default is reported", "absent-launcher", "default-model", "default start failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, node := admissionChannelService(t, true, nil)
			close(node.release)
			// A missing inventory cannot disprove a launcher. Supply an actual
			// device catalog so the unavailable pick fails before dispatch.
			f.mu.Lock()
			f.launcherList = []proto.Launcher{{Name: "local-runner", Agent: "claude", Source: "zshrc"}}
			f.mu.Unlock()
			setModel(t, s, "assistant", ModelBinding{Provider: "launcher.claude", Model: "default-model"})
			const text = "first channel message"
			f.beforeNodeCall(DeviceAssistantSend, func(_ context.Context, p DeviceCall) error {
				var sent struct{ Text, Model string }
				if err := json.Unmarshal(p.Params, &sent); err != nil {
					t.Errorf("decode start: %v", err)
					return err
				}
				if p.Device != "server" || sent.Model != tc.wantModel || !strings.Contains(sent.Text, text) {
					t.Errorf("unexpected start on %q with model %q and text %q", p.Device, sent.Model, sent.Text)
				}
				if tc.deviceError != "" {
					return errors.New(tc.deviceError)
				}
				return nil
			})
			sess, err := s.startChannelConversation(t.Context(), "examplechat", "server", &channelFirstTurn{
				Text: text,
				Pick: &models.TierCandidate{Launcher: tc.launcher, Model: "selected-model"},
			})
			if n := node.starts.Load(); n != 1 {
				t.Fatalf("got %d device starts, want exactly one", n)
			}
			if tc.deviceError == "" {
				if err != nil || sess.SessionID == "" {
					t.Fatalf("start returned session %q, err %v", sess.SessionID, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.deviceError) || sess.SessionID != "" {
				t.Fatalf("got session %q, err %v, want device error %q", sess.SessionID, err, tc.deviceError)
			}
		})
	}
}
