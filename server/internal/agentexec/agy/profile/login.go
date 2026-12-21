package profile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy"
	"github.com/nwverse/persona/server/internal/lazyre"
)

const agyProfileToken = "antigravity-oauth-token"

type agyProfileStatus struct {
	profile
	SignedIn bool   `json:"signed_in"`
	Identity string `json:"identity,omitempty"`
}

func writeAgyProfileStatus(home, id string, asJSON bool, out io.Writer, profiles []profile) error {
	status := make([]agyProfileStatus, 0, len(profiles))
	for _, profile := range profiles {
		if id != "" && id != profile.ID {
			continue
		}
		identity, valid, err := readAgyProfileSignIn(home, profile.ID)
		if err != nil {
			return err
		}
		status = append(status, agyProfileStatus{profile, valid, identity})
	}
	if id != "" && len(status) == 0 {
		return errors.New("agy-profile: unknown profile")
	}
	if asJSON {
		return json.NewEncoder(out).Encode(status)
	}
	for _, profile := range status {
		if _, err := fmt.Fprintf(out, "%s\t%s\tenabled=%t\tpriority=%d\tsigned_in=%t\t%s\n",
			agyProfilePrefix+profile.ID, profile.DisplayName, profile.Enabled, profile.Priority, profile.SignedIn, profile.Identity); err != nil {
			return err
		}
	}
	return nil
}

func readAgyProfileSignIn(home, id string) (string, bool, error) {
	identity, _, valid, err := readAgyProfileSignInAccount(home, id)
	return identity, valid, err
}

// readAgyProfileSignInAccount is readAgyProfileSignIn plus the email the sign-in names ("" when none), read from the
// same open of the token file.
func readAgyProfileSignInAccount(home, id string) (identity, email string, valid bool, err error) {
	root, err := openAgyProfileRegistry(home, false)
	if err != nil {
		return "", "", false, err
	}
	defer root.Close()
	virtual, err := openAgyVirtualHome(root, id, false)
	if err != nil {
		return "", "", false, err
	}
	defer virtual.Close()
	data, err := openAgyProfileData(virtual, false)
	if err != nil {
		return "", "", false, err
	}
	defer data.Close()
	tokenName := agyProfileToken
	if sessionInfo, sessionErr := data.Lstat(agy.UnifiedSessionFile); sessionErr == nil {
		if !sessionInfo.Mode().IsRegular() {
			return "", "", false, errors.New("agy-profile: unable to read private sign-in")
		}
		tokenName = agy.UnifiedTokenFile
	} else if !errors.Is(sessionErr, os.ErrNotExist) {
		return "", "", false, errors.New("agy-profile: unable to read private sign-in")
	}
	info, err := data.Lstat(tokenName)
	if errors.Is(err, os.ErrNotExist) {
		return "", "", false, nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return "", "", false, errors.New("agy-profile: unable to read private sign-in")
	}
	file, err := openNoBlockInRoot(data, tokenName)
	if err != nil {
		return "", "", false, errors.New("agy-profile: unable to read private sign-in")
	}
	defer file.Close()
	if opened, err := file.Stat(); err != nil || !os.SameFile(info, opened) {
		return "", "", false, errors.New("agy-profile: sign-in file changed during access")
	}
	const maxTokenSize = 1 << 20
	contents, err := io.ReadAll(io.LimitReader(file, maxTokenSize+1))
	if err != nil || len(contents) > maxTokenSize {
		return "", "", false, errors.New("agy-profile: unable to read private sign-in")
	}
	identity, valid = agy.ParseToken(string(contents))
	return identity, agy.TokenEmail(string(contents)), valid, nil
}

func agyProfileBinding(identity string, signedIn bool) string {
	if !signedIn {
		return ""
	}
	if parts := strings.Split(identity, ":"); len(parts) == 3 && parts[0] == "account" && parts[1] != agy.SignInDigest("") {
		return "email:" + parts[1]
	}
	return identity
}

// LoginAgyProfile invokes the installed CLI's OAuth login in the profile HOME.
// FindExecutable locates the installed Antigravity CLI. The node root injects
// its platform-aware lookup; tests override it.
var FindExecutable func() string

// Login runs the Antigravity CLI OAuth login in a profile's private HOME.
func Login(ctx context.Context, home, id string, noBrowser bool, in io.Reader, out io.Writer) error {
	return LoginWithFinder(ctx, home, id, noBrowser, in, out, FindExecutable)
}

// LoginWithFinder is Login with an explicit executable lookup port.
func LoginWithFinder(ctx context.Context, home, id string, noBrowser bool, in io.Reader, out io.Writer, findBin func() string) error {
	if !validAgyProfileID(id) {
		return errors.New("agy-profile: invalid profile ID")
	}
	root, err := openAgyProfileRegistry(home, false)
	if err != nil {
		return err
	}
	defer root.Close()
	lock, err := lockAgyProfiles(root, id+".login.lock")
	if err != nil {
		return err
	}
	defer lock.Close()
	env, err := enabledAgyProfileEnv(home, id)
	if err != nil {
		return err
	}
	bin := findBin()
	if bin == "" {
		return errors.New("agy-profile: Antigravity CLI executable not found")
	}
	args := []string{"login"}
	if noBrowser {
		args = append(args, "--no-browser")
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = env["HOME"]
	cmd.Env = agyProfileProcessEnv(cmd.Environ(), env)
	cmd.Stdin = in
	filter := &agyLoginOutput{out: out}
	cmd.Stdout, cmd.Stderr = filter, filter
	cmd.WaitDelay = 2 * time.Second
	err = cmd.Run()
	filter.flush()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return errors.New("agy-profile: Antigravity CLI login failed")
	}
	if _, valid, err := readAgyProfileSignIn(home, id); err != nil {
		return err
	} else if !valid {
		return errors.New("agy-profile: Antigravity CLI did not write a valid sign-in")
	}
	return nil
}

type agyLoginOutput struct {
	out     io.Writer
	line    []byte
	discard bool
	shown   bool
}

func (w *agyLoginOutput) Write(data []byte) (int, error) {
	size := len(data)
	for len(data) != 0 {
		line, rest, complete := bytes.Cut(data, []byte{'\n'})
		w.discard = w.discard || len(w.line)+len(line) > 16<<10
		if !w.discard {
			w.line = append(w.line, line...)
		}
		if complete {
			w.flush()
		}
		data = rest
	}
	return size, nil
}

var agyLoginURL = lazyre.New(`https://accounts\.google\.com/o/oauth2/(?:v2/)?auth\?[^\s<>"']+`)

func (w *agyLoginOutput) flush() {
	if !w.shown && !w.discard {
		for _, raw := range agyLoginURL.FindAll(w.line, -1) {
			if href := agyOAuthAuthorizationURL(string(raw)); href != "" {
				fmt.Fprintln(w.out, "Open this Google authorization URL. If Google provides a verification code, paste it here.")
				fmt.Fprintln(w.out, href)
				w.shown = true
				break
			}
		}
	}
	w.line = w.line[:0]
	w.discard = false
}

func agyOAuthAuthorizationURL(raw string) string {
	href, err := url.Parse(raw)
	if err != nil || href.Fragment != "" || href.User != nil || href.Host != "accounts.google.com" {
		return ""
	}
	values, err := url.ParseQuery(href.RawQuery)
	if err != nil || values.Get("response_type") != "code" ||
		!strings.HasSuffix(values.Get("client_id"), ".apps.googleusercontent.com") {
		return ""
	}
	for key, value := range values {
		if len(value) != 1 || strings.ContainsAny(value[0], "\r\n\x00") {
			return ""
		}
		switch key {
		case "client_id", "response_type", "redirect_uri", "scope", "state", "code_challenge",
			"code_challenge_method", "access_type", "prompt", "include_granted_scopes":
		default:
			return ""
		}
	}
	href.RawQuery = values.Encode()
	return href.String()
}
