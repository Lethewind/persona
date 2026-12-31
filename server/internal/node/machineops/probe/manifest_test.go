package probe

import (
	"context"
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// T1: Read-only manifest zero-leak (proxy creds, private IPs, git tokens redacted; symlinks skipped;
// 512-file and 8 MiB bounds enforced; zero disk writes / installs).
func TestCapabilityManifestZeroLeakAndReadOnly(t *testing.T) {
	home := t.TempDir()
	dataDir := filepath.Join(home, ".persona")
	skillsDir := filepath.Join(home, "skills")
	secretOutside := filepath.Join(home, "outside-secret.txt")
	if err := os.WriteFile(secretOutside, []byte("super-secret-outside-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(skillsDir, "review"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillsDir, "review", "SKILL.md"), []byte("# Review skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Plant symlinks inside skillsDir: both file symlink and dir symlink must be skipped.
	if err := os.Symlink(secretOutside, filepath.Join(skillsDir, "review", "leak-link.txt")); err != nil {
		t.Fatal(err)
	}
	outsideDir := filepath.Join(home, "outside-dir")
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outsideDir, "secret.md"), []byte("do-not-read"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(skillsDir, "linked-dir")); err != nil {
		t.Fatal(err)
	}

	// Create test git repos under repoRoots with token-embedded, private-IP, local-file, and custom-SSH origins.
	repoRoot := filepath.Join(home, "repos")
	writeRepo := func(name, remote string) {
		gitDir := filepath.Join(repoRoot, name, ".git")
		if err := os.MkdirAll(gitDir, 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := "[core]\n\trepositoryformatversion = 0\n[remote \"origin\"]\n\turl = " + remote + "\n"
		if err := os.WriteFile(filepath.Join(gitDir, "config"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	privateRepoIP := netip.AddrFrom4([4]byte{10, 20, 30, 40}).String()
	lanRepoIP := netip.AddrFrom4([4]byte{192, 168, 1, 99}).String()
	proxyIP := netip.AddrFrom4([4]byte{10, 0, 0, 5}).String()

	writeRepo("public-token", "https://oauth2:ghp_SuperSecretToken987654321@github.com/nwverse/persona.git")
	writeRepo("private-ip", "https://admin:hunter2@"+privateRepoIP+"/internal/secret-repo.git")
	writeRepo("lan-ip", "git@"+lanRepoIP+":private/lan.git")
	writeRepo("local-file", "file:///Users/localuser/private-repo.git")
	writeRepo("custom-ssh", "ssh://secretuser@git.example.com/team/service.git")

	// Snapshot home before probe to confirm strictly read-only execution (zero disk writes).
	before := snapshotTree(t, home)

	env := map[string]string{
		"PATH":                       "/usr/bin",
		"HTTP_PROXY":                 "http://proxyuser:proxypass123@" + proxyIP + ":8080",
		"HTTPS_PROXY":                "http://proxyuser:proxypass123@" + proxyIP + ":8080",
		"PERSONA_SKILLS_DIR":         skillsDir,
		"PERSONA_NODE_EGRESS_CLASS":  "corp-egress",
		"PERSONA_NODE_EGRESS_REGION": "us-west-2",
		"PERSONA_NODE_REPO_ROOTS":    repoRoot,
	}
	now := time.Date(2026, 12, 20, 7, 0, 0, 0, time.UTC)
	local := NewLocal(home, dataDir, nil)
	local.toolchain.deps = &toolchainDeps{
		goos:   "linux",
		goarch: "amd64",
		home:   home,
		getenv: func(k string) string { return env[k] },
		now:    func() time.Time { return now },
		lookPathIn: func(name string, _ []string) string {
			switch name {
			case "git", "go":
				return "/usr/bin/" + name
			default:
				return ""
			}
		},
		run: func(_ context.Context, _ []string, name string, _ ...string) ([]byte, error) {
			switch filepath.Base(name) {
			case "git":
				return []byte("git version 2.47.1\n"), nil
			case "go":
				return []byte("go version go1.27.1 linux/amd64\n"), nil
			default:
				return nil, os.ErrNotExist
			}
		},
	}

	manifest, err := local.CapabilityManifest(t.Context(), proto.MachineCapabilityManifestParams{Refresh: true})
	if err != nil {
		t.Fatalf("CapabilityManifest: %v", err)
	}
	after := snapshotTree(t, home)
	if before != after {
		t.Fatalf("CapabilityManifest modified disk state:\nbefore:\n%s\nafter:\n%s", before, after)
	}

	rawJSON, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	payload := string(rawJSON)
	for _, forbidden := range []string{
		"proxyuser", "proxypass123", proxyIP, "8080",
		"ghp_SuperSecretToken987654321", "oauth2",
		privateRepoIP, lanRepoIP, "hunter2", "localuser",
		"secretuser", "super-secret-outside-token", "do-not-read", "linked-dir", "file:",
	} {
		if strings.Contains(payload, forbidden) {
			t.Fatalf("manifest leaked forbidden token %q: %s", forbidden, payload)
		}
	}

	if manifest.SchemaVersion != proto.CapabilityManifestSchemaV1 || manifest.OS != "linux" || manifest.Arch != "amd64" {
		t.Fatalf("unexpected header: %+v", manifest)
	}
	if !manifest.Egress.ProxyConfigured || manifest.Egress.Class != "corp-egress" || manifest.Egress.Region != "us-west-2" {
		t.Fatalf("unexpected egress: %+v", manifest.Egress)
	}
	if !strings.HasPrefix(manifest.Skills.Fingerprint, "s1-") || len(manifest.Skills.Fingerprint) != 3+64 || manifest.Skills.FileCount != 1 {
		t.Fatalf("unexpected skills summary: %+v", manifest.Skills)
	}

	// Verify canonical repo origins: public-token stripped to github.com/nwverse/persona,
	// custom-ssh hashed account, private-ip/lan-ip/local-file omitted.
	if len(manifest.Repos) != 2 {
		t.Fatalf("repos = %+v, want 2 sanitized network repos", manifest.Repos)
	}
	hasPersona := false
	hasHashedSSH := false
	for _, r := range manifest.Repos {
		if r.Origin == "github.com/nwverse/persona" {
			hasPersona = true
		}
		if strings.HasPrefix(r.Origin, "account-") && strings.HasSuffix(r.Origin, "@git.example.com/team/service") {
			hasHashedSSH = true
		}
	}
	if !hasPersona || !hasHashedSSH {
		t.Fatalf("unexpected repo origins: %+v", manifest.Repos)
	}

	// Changing symlink target must NOT change skill fingerprint; deterministic repeat must match.
	if err := os.WriteFile(secretOutside, []byte("modified-outside-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest2, err := local.CapabilityManifest(t.Context(), proto.MachineCapabilityManifestParams{Refresh: true})
	if err != nil {
		t.Fatal(err)
	}
	if manifest2.Skills.Fingerprint != manifest.Skills.Fingerprint {
		t.Fatalf("symlink mutation changed fingerprint: %q vs %q", manifest.Skills.Fingerprint, manifest2.Skills.Fingerprint)
	}
}

func TestSanitizeEgressLabelRejectsSecretsURLsAndIPs(t *testing.T) {
	privA := netip.AddrFrom4([4]byte{10, 0, 0, 1}).String()
	privB := netip.AddrFrom4([4]byte{192, 168, 1, 5}).String()
	for _, bad := range []string{
		"", "   ", "http://user:pass@" + privA + ":8080", "socks5://127.0.0.1:1080",
		privA, privB, "127.0.0.1", "127.1", "10.1", "012.0.0.1", "2130706433", "::1", "fe80::1",
		"user@example.com", "corp/secret", "bad..label", "-leading", "ghp_1234567890abcdef",
		strings.Repeat("a", 65),
	} {
		if got := sanitizeEgressLabel(bad); got != "" {
			t.Errorf("sanitizeEgressLabel(%q) = %q, want empty", bad, got)
		}
	}
	for _, tc := range []struct{ in, want string }{
		{"  Corp-Egress_1  ", "corp-egress_1"},
		{"us.west-2", "us.west-2"},
		{"direct", "direct"},
	} {
		if got := sanitizeEgressLabel(tc.in); got != tc.want {
			t.Errorf("sanitizeEgressLabel(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestCollectSkillFingerprintEnforcesFileAndByteCaps(t *testing.T) {
	t.Run("512 file cap", func(t *testing.T) {
		dir := t.TempDir()
		for i := 0; i < manifestMaxSkillFiles+15; i++ {
			name := filepath.Join(dir, "f-"+time.Duration(i).String()+".txt")
			if err := os.WriteFile(name, []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		got, err := collectSkillFingerprint(t.Context(), dir)
		if err != nil {
			t.Fatal(err)
		}
		if got.FileCount != manifestMaxSkillFiles || !got.Truncated || !strings.HasPrefix(got.Fingerprint, "s1-") {
			t.Fatalf("file cap not enforced: %+v", got)
		}
	})

	t.Run("8 MiB byte cap", func(t *testing.T) {
		dir := t.TempDir()
		chunk := make([]byte, 3<<20) // 3 MiB each -> 3 files = 9 MiB > 8 MiB
		for _, name := range []string{"a.bin", "b.bin", "c.bin"} {
			if err := os.WriteFile(filepath.Join(dir, name), chunk, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		got, err := collectSkillFingerprint(t.Context(), dir)
		if err != nil {
			t.Fatal(err)
		}
		if got.TotalBytes != manifestMaxSkillBytes || !got.Truncated || !strings.HasPrefix(got.Fingerprint, "s1-") {
			t.Fatalf("byte cap not enforced: %+v", got)
		}
	})
}

// Adversarial P1-1: SCP password leaks, double-@ bypasses, CGNAT/multicast/shorthand IPv4,
// trailing-dot loopback/local/internal hosts, and Windows drive prefixes must all be rejected.
func TestSanitizeRepoOriginAdversarialBypasses(t *testing.T) {
	cgnat := netip.AddrFrom4([4]byte{100, 64, 1, 10}).String()
	priv := netip.AddrFrom4([4]byte{10, 0, 0, 1}).String()
	mcast := netip.AddrFrom4([4]byte{224, 0, 0, 1}).String()
	for _, raw := range []string{
		"user:hunter2@git.example.com:team/repo.git",
		"a@b@" + priv + ":secret/repo.git",
		"a@b@git.example.com:team/repo.git",
		"https://" + cgnat + "/team/repo.git",
		"https://" + mcast + "/team/repo.git",
		"https://127.1/team/repo.git",
		"https://012.0.0.1/team/repo.git",
		"https://2130706433/team/repo.git",
		"https://[::ffff:" + priv + "]/team/repo.git",
		"https://localhost./team/repo.git",
		"https://sub.localhost/team/repo.git",
		"https://box.local/team/repo.git",
		"https://git.corp.internal/team/repo.git",
		"C:team/repo.git",
		`git@git.example.com:team\evil.git`,
		"https://git.example.com/team/repo.git?token=secret",
	} {
		if got := sanitizeRepoOrigin(raw, ""); got != "" {
			t.Errorf("sanitizeRepoOrigin(%q) = %q, want empty (rejected)", raw, got)
		}
	}
	if got := sanitizeRepoOrigin("https://user:secret@git.example.com./nwverse/persona.git", ""); got != "git.example.com/nwverse/persona" {
		t.Errorf("trailing dot public host = %q, want git.example.com/nwverse/persona", got)
	}
}

// Adversarial P1-3: Hidden files and OS/VCS metadata (.DS_Store, .git/) must not change
// Skills.Fingerprint across OSes or consume file/byte budgets.
func TestCollectSkillFingerprintSkipsDotFilesAndGitMetadata(t *testing.T) {
	dirA := t.TempDir()
	dirB := t.TempDir()
	for _, d := range []string{dirA, dirB} {
		if err := os.MkdirAll(filepath.Join(d, "review"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "review", "SKILL.md"), []byte("# Review\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Pollute dirB with macOS .DS_Store, nested .DS_Store, and .git directory.
	if err := os.WriteFile(filepath.Join(dirB, ".DS_Store"), []byte("mac-finder-junk"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirB, "review", ".DS_Store"), []byte("nested-junk"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dirB, ".git", "objects"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirB, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	gotA, err := collectSkillFingerprint(t.Context(), dirA)
	if err != nil {
		t.Fatal(err)
	}
	gotB, err := collectSkillFingerprint(t.Context(), dirB)
	if err != nil {
		t.Fatal(err)
	}
	if gotA.Fingerprint == "" || gotA.Fingerprint != gotB.Fingerprint || gotA.FileCount != 1 || gotB.FileCount != 1 {
		t.Fatalf("dot-files altered skill fingerprint: A=%+v B=%+v", gotA, gotB)
	}
}

// T4b: Hung fake CLI degrades cleanly after the 2s per-command timeout without blocking other CLIs.
func TestCapabilityManifestHungCLIDegradesWithinTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		home := t.TempDir()
		local := NewLocal(home, filepath.Join(home, ".persona"), nil)
		local.toolchain.deps = &toolchainDeps{
			goos:   "linux",
			goarch: "amd64",
			home:   home,
			getenv: func(k string) string {
				if k == "PATH" {
					return "/usr/bin"
				}
				return ""
			},
			now: time.Now,
			lookPathIn: func(name string, _ []string) string {
				switch name {
				case "git", "swift":
					return "/usr/bin/" + name
				default:
					return ""
				}
			},
			run: func(ctx context.Context, _ []string, name string, _ ...string) ([]byte, error) {
				switch filepath.Base(name) {
				case "git":
					return []byte("git version 2.48.0\n"), nil
				case "swift":
					// Simulate a hung CLI that never exits until its 2s per-command context expires.
					<-ctx.Done()
					return nil, ctx.Err()
				default:
					return nil, os.ErrNotExist
				}
			},
		}

		start := time.Now()
		manifest, err := local.CapabilityManifest(t.Context(), proto.MachineCapabilityManifestParams{Refresh: true})
		elapsed := time.Since(start)
		if err != nil {
			t.Fatalf("CapabilityManifest with hung CLI failed: %v", err)
		}
		if elapsed > 6*time.Second {
			t.Fatalf("CapabilityManifest took too long (%s) on hung CLI", elapsed)
		}

		var gitCLI, swiftCLI proto.CapabilityCLI
		for _, c := range manifest.CLIs {
			switch c.Name {
			case "git":
				gitCLI = c
			case "swift":
				swiftCLI = c
			}
		}
		if !gitCLI.Found || gitCLI.State != proto.CapabilityCLIReady || gitCLI.Version != "2.48.0" {
			t.Fatalf("healthy git degraded unexpectedly: %+v", gitCLI)
		}
		if !swiftCLI.Found || swiftCLI.State != proto.CapabilityCLIError {
			t.Fatalf("hung swift expected found+error, got: %+v", swiftCLI)
		}
	})
}

func snapshotTree(t *testing.T, root string) string {
	t.Helper()
	var lines []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		lines = append(lines, rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(lines, "\n")
}
