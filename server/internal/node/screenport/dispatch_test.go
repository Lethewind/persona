package screenport

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"testing"

	"github.com/nwverse/persona/server/internal/rpc"
)

type fakeMedia struct{ called string }

func (f *fakeMedia) Dial(context.Context, json.RawMessage) (any, error) {
	f.called = "dial"
	return "dial", nil
}
func (f *fakeMedia) Phone(context.Context, json.RawMessage) (any, error) {
	f.called = "phone"
	return "phone", nil
}
func (f *fakeMedia) InstallHelper(context.Context, json.RawMessage) (any, error) {
	f.called = "install"
	return "install", nil
}
func (f *fakeMedia) Observe(_ string, c net.Conn) net.Conn { return c }
func (f *fakeMedia) SignedIn(string) bool                  { return false }
func (f *fakeMedia) AskPermission(string, func())          {}
func (f *fakeMedia) EndAll()                               {}

func TestScreenMethodForwardsToTheMediaService(t *testing.T) {
	for method, want := range map[string]string{"screen.dial": "dial", "screen.phone": "phone", "screen.helper_install": "install"} {
		media := &fakeMedia{}
		got, err := ScreenMethod(media, method, context.Background(), nil)
		if err != nil || got != want || media.called != want {
			t.Fatalf("%s: got %v, %v, called %q", method, got, err, media.called)
		}
	}
}

func TestScreenMethodWithoutTheModuleKeepsTheUnavailableErrors(t *testing.T) {
	for method, code := range map[string]string{"screen.dial": "video_unavailable", "screen.phone": "unavailable", "screen.helper_install": "video_unavailable"} {
		_, err := ScreenMethod(nil, method, context.Background(), nil)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != code {
			t.Fatalf("%s: err = %v, want code %s", method, err, code)
		}
	}
}

// A media service that only serves the live screen (no HelperInstaller) refuses the install.
type bareMedia struct{ Media }

func TestScreenMethodWithoutAnInstallerRefusesTheInstall(t *testing.T) {
	_, err := ScreenMethod(bareMedia{}, "screen.helper_install", context.Background(), nil)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "video_unavailable" {
		t.Fatalf("err = %v, want video_unavailable", err)
	}
}

func TestScreenMethodRefusesAnUnknownMethod(t *testing.T) {
	if _, err := ScreenMethod(&fakeMedia{}, "screen.nope", context.Background(), nil); err == nil {
		t.Fatal("want an error")
	}
}

// A Media interface that holds a nil pointer is no media service either: it answers the unavailable errors instead of
// being dereferenced.
func TestScreenMethodTreatsATypedNilMediaAsAbsent(t *testing.T) {
	var media *fakeMedia
	for method, code := range map[string]string{
		"screen.dial": "video_unavailable", "screen.phone": "unavailable",
		"screen.helper_install": "video_unavailable", "screen.nope": "unknown_method",
	} {
		_, err := ScreenMethod(media, method, context.Background(), nil)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != code {
			t.Fatalf("%s: err = %v, want code %s", method, err, code)
		}
	}
}
