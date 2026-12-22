package codec

import (
	"bytes"
	"compress/bzip2"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

const Notice = "OpenH264 Video Codec provided by Cisco Systems, Inc."
const Version = "2.7.0"
const origin = "https://ciscobinary.openh264.org/"
const limit = 8 << 20

type binarySpec struct{ suffix, archive, digest string }

// The uncompressed SHA-256 values match Cisco's .signed.sha256.txt files.
var platforms = map[string]binarySpec{
	"linux/amd64":  {"linux64.8.so", "44ad0dd2c5af2bac84d26f89f2eb4e268708b8739323d15d33837f7221ce4980", "1522f873a482923c5ec018a4415e1866898197528828c50f90fd300c94620df3"},
	"linux/arm64":  {"linux-arm64.8.so", "74c7a1d02003d80daf2b4bc7bbb02f73e5548debd4c158b495e1f83d80ebd136", "9ac664b0154fd0868491c2a904397b8a05779874c0603b8b1f16ad15de1ffd82"},
	"darwin/arm64": {"mac-arm64.dylib", "c9f2338359093a3e0628e01717be373c6948994a6070a706d303f052013e2b5f", "2e1ae3cd10c08328ca03a1f304fd2a1a2a7e5658c6d5a8582101a963f7995ef0"},
	"darwin/amd64": {"mac-x64.dylib", "ad0da308841f532c14eaf6aee7c2284761862c834561ad2b7af1bfaae13b9130", "31d38bcbe9348e9b44ca38dd08fa1e2af79ffce6521276449ef05e3cd39136f4"},
}

func verify(r io.Reader, want string) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if len(b) > limit || fmt.Sprintf("%x", sha256.Sum256(b)) != want {
		return nil, errors.New("OpenH264 SHA-256 mismatch; refusing to load this file")
	}
	return b, nil
}
func readFile(path, digest string) ([]byte, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, errors.New("OpenH264 must be a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return verify(f, digest)
}
func (s binarySpec) download(ctx context.Context, name string) ([]byte, error) {
	client := http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+name+".bz2", nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, errors.New("cannot download OpenH264 from Cisco; check internet access or set a local OpenH264 path")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("Cisco OpenH264 download returned HTTP %d; retry or set a local OpenH264 path", resp.StatusCode)
	}
	b, err := verify(resp.Body, s.archive)
	if err != nil {
		return nil, fmt.Errorf("OpenH264 download: %w", err)
	}
	return verify(bzip2.NewReader(bytes.NewReader(b)), s.digest)
}

// Load stages verified bytes privately: never dlopen a user-controlled path
// or a cache pathname that might be replaced between verification and load.
func Load(ctx context.Context, dataDir, local string, enabled bool) (*Library, error) {
	if !enabled {
		return nil, errors.New("OpenH264 is disabled in settings")
	}
	s, ok := platforms[runtime.GOOS+"/"+runtime.GOARCH]
	if !ok {
		return nil, errors.New("OpenH264 is unavailable on this platform")
	}
	dir := filepath.Join(dataDir, "openh264")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return nil, errors.New("OpenH264 cache must be a private directory")
	}
	name := "libopenh264-" + Version + "-" + s.suffix
	cache := filepath.Join(dir, name)
	var b []byte
	save := false
	if local != "" {
		if !filepath.IsAbs(local) {
			return nil, errors.New("local OpenH264 path must be absolute")
		}
		b, err = readFile(local, s.digest)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
				return nil, errors.New("local OpenH264 file is missing or unreadable")
			}
			return nil, fmt.Errorf("local OpenH264: %w", err)
		}
	} else {
		b, err = readFile(cache, s.digest)
		if errors.Is(err, os.ErrNotExist) {
			b, err = s.download(ctx, name)
			save = true
		}
		if err != nil {
			return nil, err
		}
	}
	tmp, err := os.CreateTemp(dir, ".verified-*-"+s.suffix)
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(b)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, err
	}
	if _, err = readFile(tmp.Name(), s.digest); err != nil {
		return nil, err
	}
	lib, err := open(tmp.Name())
	if err != nil {
		return nil, err
	}
	if save {
		if err = os.Rename(tmp.Name(), cache); err != nil {
			return nil, fmt.Errorf("cannot cache OpenH264: %w", err)
		}
	}
	return lib, nil
}
