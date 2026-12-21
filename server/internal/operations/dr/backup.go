package dr

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/managerconf"
	"github.com/nwverse/persona/server/internal/operations/backup"
	"github.com/nwverse/persona/server/internal/secretkey"
)

const (
	drManifestFormat = 1
	drManifestName   = "manifest.json"
	drMaxManifestLen = 8 << 20
	drMaxWALFiles    = 100_000
	drHubDumpName    = "db/hub.dump"
	drMgrDumpName    = "db/manager.dump"
	drHubKeyName     = "runtime/secret.key"
	drMgrKeyName     = "runtime/managers/assistant/secret.key"
	defaultDRTimeout = 15 * time.Minute
)

type drManifest struct {
	Format                int               `json:"format"`
	CreatedAt             time.Time         `json:"created_at"`
	Hub                   drDatabaseEntry   `json:"hub"`
	Manager               *drDatabaseEntry  `json:"manager,omitempty"`
	HubKeyFingerprint     string            `json:"hub_key_fingerprint,omitempty"`
	ManagerKeyFingerprint string            `json:"manager_key_fingerprint,omitempty"`
	TLSCerts              map[string]string `json:"tls_certs,omitempty"`
	WALArchive            *drWALArchive     `json:"wal_archive,omitempty"`
	Files                 []drFileEntry     `json:"files"`
}

type drDatabaseEntry struct {
	Part          string         `json:"part"`
	Database      string         `json:"database"`
	ServerVersion string         `json:"server_version"`
	DumpPath      string         `json:"dump_path"`
	Watermark     db.DRWatermark `json:"watermark"`
}

type drWALArchive struct {
	Directory string        `json:"directory"`
	Files     []drWALRecord `json:"files"`
}

type drWALRecord struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type drFileEntry struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Mode   uint32 `json:"mode"`
}

type targetOpts struct {
	home, databaseURL, managerDatabaseURL, hubContainer, managerContainer, bundleHome string
	homeExplicit                                                                      bool
}

type backupOpts struct {
	targetOpts
	output        string
	key           keySpec
	walArchiveDir string
	chunkSize     uint32
	timeout       time.Duration
}

type backupResult struct {
	Output         string   `json:"output"`
	ArchiveSHA256  string   `json:"archive_sha256"`
	ArchiveBytes   int64    `json:"archive_bytes"`
	Databases      []string `json:"databases"`
	HubTailSeq     int64    `json:"hub_tail_seq"`
	ManagerTailSeq int64    `json:"manager_tail_seq,omitempty"`
	WALFileCount   int      `json:"wal_file_count,omitempty"`
	CreatedAt      string   `json:"created_at"`
}

func createBackup(ctx context.Context, opts backupOpts) (backupResult, error) {
	if opts.output == "" {
		return backupResult{}, errors.New("--output is required")
	}
	if err := opts.key.verifyReadable(); err != nil {
		return backupResult{}, err
	}
	if _, err := os.Lstat(opts.output); err == nil {
		return backupResult{}, fmt.Errorf("backup output %s already exists; refusing to overwrite", opts.output)
	} else if !errors.Is(err, os.ErrNotExist) {
		return backupResult{}, err
	}
	if opts.timeout <= 0 {
		opts.timeout = defaultDRTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, opts.timeout)
	defer cancel()

	hubTarget, mgrTarget, hasManager, err := resolveTargets(opts.targetOpts)
	if err != nil {
		return backupResult{}, err
	}
	if err := backup.CheckClient(hubTarget, "pg_dump"); err != nil {
		return backupResult{}, err
	}
	if hasManager {
		if err := backup.CheckClient(mgrTarget, "pg_dump"); err != nil {
			return backupResult{}, err
		}
	}

	parent := filepath.Dir(opts.output)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return backupResult{}, err
	}
	staging, err := os.MkdirTemp(parent, ".persona-dr-backup-*")
	if err != nil {
		return backupResult{}, err
	}
	defer os.RemoveAll(staging)

	manifest := drManifest{Format: drManifestFormat, CreatedAt: time.Now().UTC()}
	if manifest.Hub, err = dumpOnlineDatabase(ctx, hubTarget, staging, drHubDumpName); err != nil {
		return backupResult{}, err
	}
	dbs := []string{"hub"}
	if hasManager {
		mgrEntry, err := dumpOnlineDatabase(ctx, mgrTarget, staging, drMgrDumpName)
		if err != nil {
			return backupResult{}, err
		}
		manifest.Manager = &mgrEntry
		dbs = append(dbs, "manager")
	}
	if opts.home != "" {
		if err := collectRuntimeArtifacts(opts.home, staging, &manifest); err != nil {
			return backupResult{}, err
		}
	}
	if opts.walArchiveDir != "" {
		if manifest.WALArchive, err = scanWALArchive(ctx, opts.walArchiveDir); err != nil {
			return backupResult{}, err
		}
	}
	if manifest.Files, err = collectStagedFiles(staging); err != nil {
		return backupResult{}, err
	}
	if err := manifest.validate(); err != nil {
		return backupResult{}, err
	}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return backupResult{}, err
	}
	manifestBytes = append(manifestBytes, '\n')
	if len(manifestBytes) > drMaxManifestLen {
		return backupResult{}, fmt.Errorf("DR manifest size %d exceeds %d byte limit", len(manifestBytes), drMaxManifestLen)
	}
	if err := writeFile0600(filepath.Join(staging, drManifestName), func(w io.Writer) error {
		_, wErr := w.Write(manifestBytes)
		return wErr
	}); err != nil {
		return backupResult{}, err
	}

	members := make([]string, 0, len(manifest.Files)+1)
	members = append(members, drManifestName)
	for _, f := range manifest.Files {
		members = append(members, f.Path)
	}
	sha, size, err := publishEncryptedArchive(ctx, staging, members, opts.output, opts.key, opts.chunkSize)
	if err != nil {
		return backupResult{}, err
	}
	res := backupResult{
		Output: opts.output, ArchiveSHA256: sha, ArchiveBytes: size, Databases: dbs,
		HubTailSeq: manifest.Hub.Watermark.TailSeq, CreatedAt: manifest.CreatedAt.Format(time.RFC3339),
	}
	if manifest.Manager != nil {
		res.ManagerTailSeq = manifest.Manager.Watermark.TailSeq
	}
	if manifest.WALArchive != nil {
		res.WALFileCount = len(manifest.WALArchive.Files)
	}
	return res, nil
}

func dumpOnlineDatabase(ctx context.Context, target backup.Target, staging, dumpRel string) (drDatabaseEntry, error) {
	conn, err := backup.Connect(ctx, target, target.Database, "personad-dr-backup")
	if err != nil {
		return drDatabaseEntry{}, fmt.Errorf("connect %s database: %w", target.Part, err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()

	dumpFull := filepath.Join(staging, filepath.FromSlash(dumpRel))
	var entry drDatabaseEntry
	err = pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var serverVer, snapshot string
		if err := tx.QueryRow(ctx, `SHOW server_version`).Scan(&serverVer); err != nil {
			return err
		}
		wm, err := db.ReadDRWatermarkTx(ctx, tx, target.Part)
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT pg_export_snapshot()`).Scan(&snapshot); err != nil {
			return err
		}
		if err := writeFile0600(dumpFull, func(w io.Writer) error {
			return backup.DumpSnapshot(ctx, target, snapshot, w)
		}); err != nil {
			return err
		}
		entry = drDatabaseEntry{Part: target.Part, Database: target.Database, ServerVersion: serverVer, DumpPath: dumpRel, Watermark: wm}
		return nil
	})
	if err != nil {
		return drDatabaseEntry{}, err
	}
	if info, err := os.Stat(dumpFull); err != nil || info.Size() == 0 {
		return drDatabaseEntry{}, fmt.Errorf("%s pg_dump produced an empty archive", target.Part)
	}
	return entry, nil
}

func collectRuntimeArtifacts(home, staging string, m *drManifest) error {
	homeAbs, err := filepath.Abs(home)
	if err != nil {
		return err
	}
	copyReg := func(src, rel string) (bool, error) {
		info, err := os.Lstat(src)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil || !info.Mode().IsRegular() {
			return false, fmt.Errorf("runtime artifact %s is not a regular file", rel)
		}
		in, err := os.Open(src)
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		defer in.Close()
		opened, err := in.Stat()
		if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
			return false, fmt.Errorf("runtime artifact %s changed while copying", rel)
		}
		return true, writeFile0600(filepath.Join(staging, filepath.FromSlash(rel)), func(w io.Writer) error {
			_, cErr := io.Copy(w, in)
			return cErr
		})
	}
	if _, err := copyReg(filepath.Join(homeAbs, "hub.json"), "runtime/hub.json"); err != nil {
		return err
	}
	if m.Manager != nil {
		if _, err := copyReg(managerconf.DefaultFile(homeAbs), "runtime/managers/assistant/manager.json"); err != nil {
			return err
		}
	}
	collectKey := func(src, rel string) (string, error) {
		ok, err := copyReg(src, rel)
		if err != nil || !ok {
			return "", err
		}
		staged := filepath.Join(staging, filepath.FromSlash(rel))
		raw, err := secretkey.ReadKey(staged)
		if err != nil {
			return "", fmt.Errorf("read %s: %w", rel, err)
		}
		fp := secretkey.Fingerprint(raw)
		clear(raw)
		if _, err := copyReg(secretkey.PrevPath(src), rel+".prev"); err != nil {
			return "", err
		}
		matches, err := filepath.Glob(secretkey.NextGlob(src))
		if err != nil {
			return "", err
		}
		sort.Strings(matches)
		for _, match := range matches {
			if base := filepath.Base(match); !strings.Contains(base, ".tmp-") {
				if _, err := copyReg(match, path.Join(path.Dir(rel), base)); err != nil {
					return "", err
				}
			}
		}
		return fp, nil
	}
	if m.HubKeyFingerprint, err = collectKey(filepath.Join(homeAbs, managerconf.SecretKey), drHubKeyName); err != nil {
		return err
	}
	if m.Manager != nil {
		if m.ManagerKeyFingerprint, err = collectKey(filepath.Join(managerconf.DefaultDir(homeAbs), managerconf.SecretKey), drMgrKeyName); err != nil {
			return err
		}
	}
	tlsDir := filepath.Join(homeAbs, "tls")
	tlsInfo, err := os.Lstat(tlsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if !tlsInfo.IsDir() || tlsInfo.Mode()&os.ModeSymlink != 0 {
		return errors.New("runtime tls path must be a regular directory, not a symlink")
	}
	entries, err := os.ReadDir(tlsDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		src := filepath.Join(tlsDir, e.Name())
		rel := path.Join("runtime/tls", e.Name())
		ok, err := copyReg(src, rel)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		if low := strings.ToLower(e.Name()); strings.HasSuffix(low, ".crt") || strings.HasSuffix(low, ".pem") {
			staged := filepath.Join(staging, filepath.FromSlash(rel))
			digest, _, err := sha256File(staged)
			if err != nil {
				return err
			}
			if m.TLSCerts == nil {
				m.TLSCerts = map[string]string{}
			}
			m.TLSCerts[e.Name()] = digest
		}
	}
	return nil
}

func scanWALArchive(ctx context.Context, dir string) (*drWALArchive, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read --wal-archive-dir: %w", err)
	}
	out := &drWALArchive{Directory: filepath.Clean(dir)}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if len(out.Files) >= drMaxWALFiles {
			return nil, fmt.Errorf("--wal-archive-dir exceeds %d file limit", drMaxWALFiles)
		}
		full := filepath.Join(dir, e.Name())
		fi, err := os.Lstat(full)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		digest, size, err := sha256File(full)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out.Files = append(out.Files, drWALRecord{Name: e.Name(), Size: size, SHA256: digest})
	}
	sort.Slice(out.Files, func(i, j int) bool { return out.Files[i].Name < out.Files[j].Name })
	return out, nil
}

func collectStagedFiles(staging string) ([]drFileEntry, error) {
	var files []drFileEntry
	err := filepath.WalkDir(staging, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("staging contains non-regular file %s", p)
		}
		rel, err := filepath.Rel(staging, p)
		if err != nil {
			return err
		}
		member := filepath.ToSlash(rel)
		if member == drManifestName {
			return nil
		}
		digest, size, err := sha256File(p)
		if err != nil {
			return err
		}
		files = append(files, drFileEntry{Path: member, Size: size, SHA256: digest, Mode: uint32(info.Mode().Perm())})
		return nil
	})
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files, err
}

func (m *drManifest) validate() error {
	if m.Format != drManifestFormat || m.Hub.Part != "hub" || m.Hub.Watermark.Part != "hub" ||
		m.Hub.Database == "" || m.Hub.DumpPath != drHubDumpName ||
		m.Hub.Watermark.SchemaCount <= 0 || len(m.Hub.Watermark.TableRows) == 0 {
		return errors.New("invalid DR manifest header or hub database metadata")
	}
	if _, ok := m.Hub.Watermark.TableRows["hub_settings"]; !ok {
		return errors.New("DR manifest hub watermark is missing hub_settings table")
	}
	if _, ok := m.Hub.Watermark.TableRows["hub_dr_quarantine"]; !ok {
		return errors.New("DR manifest hub watermark is missing hub_dr_quarantine table")
	}
	if m.Manager != nil {
		if m.Manager.Part != "manager" || m.Manager.Watermark.Part != "manager" ||
			m.Manager.Database == "" || m.Manager.DumpPath != drMgrDumpName ||
			m.Manager.Watermark.SchemaCount <= 0 || len(m.Manager.Watermark.TableRows) == 0 {
			return errors.New("invalid DR manifest manager database metadata")
		}
		if _, ok := m.Manager.Watermark.TableRows["manager_writer_leases"]; !ok {
			return errors.New("DR manifest manager watermark is missing manager_writer_leases table")
		}
		if _, ok := m.Manager.Watermark.TableRows["manager_dr_quarantine"]; !ok {
			return errors.New("DR manifest manager watermark is missing manager_dr_quarantine table")
		}
	}
	seen := make(map[string]bool, len(m.Files))
	for _, f := range m.Files {
		b, hexErr := hex.DecodeString(f.SHA256)
		if !validDRMember(f.Path) || seen[f.Path] || f.Size < 0 || hexErr != nil || len(b) != sha256.Size || f.Mode != 0o600 {
			return fmt.Errorf("invalid or duplicate DR archive member %q", f.Path)
		}
		seen[f.Path] = true
	}
	if !seen[drHubDumpName] {
		return errors.New("DR manifest is missing required hub database dump member")
	}
	if m.Manager != nil && !seen[drMgrDumpName] {
		return errors.New("DR manifest is missing required manager database dump member")
	}
	if m.Manager == nil && seen[drMgrDumpName] {
		return errors.New("DR manifest contains db/manager.dump without manager database metadata")
	}
	if seen[drHubKeyName] != (m.HubKeyFingerprint != "") {
		return errors.New("DR manifest hub_key_fingerprint does not match bundled hub secret.key")
	}
	if seen[drMgrKeyName] != (m.ManagerKeyFingerprint != "") {
		return errors.New("DR manifest manager_key_fingerprint does not match bundled manager secret.key")
	}
	if m.Manager != nil && m.Manager.Watermark.SealingKey != "" && m.ManagerKeyFingerprint != m.Manager.Watermark.SealingKey {
		return errors.New("DR manifest manager_key_fingerprint does not match manager sealing_key")
	}
	return nil
}

func validDRMember(name string) bool {
	if name == "" || name == "." || name == ".." || strings.HasPrefix(name, "/") ||
		strings.HasPrefix(name, "../") || strings.Contains(name, "\\") || path.Clean(name) != name {
		return false
	}
	return name == drHubDumpName || name == drMgrDumpName || strings.HasPrefix(name, "runtime/")
}

func publishEncryptedArchive(ctx context.Context, staging string, members []string, output string, spec keySpec, chunkSize uint32) (string, int64, error) {
	parent := filepath.Dir(output)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", 0, err
	}
	tmp, err := os.CreateTemp(parent, ".persona-dr-publish-*")
	if err != nil {
		return "", 0, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return "", 0, err
	}
	hasher := sha256.New()
	var written countingWriter
	pr, pw := io.Pipe()
	tarErrCh := make(chan error, 1)
	go func() {
		tErr := writeTarMembers(ctx, pw, staging, members)
		_ = pw.CloseWithError(tErr)
		tarErrCh <- tErr
	}()
	_, encErr := encryptStream(io.MultiWriter(tmp, hasher, &written), pr, spec, chunkSize)
	_ = pr.CloseWithError(encErr)
	tarErr := <-tarErrCh
	if err := errors.Join(encErr, tarErr, tmp.Sync(), tmp.Close(), ctx.Err()); err != nil {
		return "", 0, err
	}
	if err := os.Link(tmpName, output); err != nil {
		return "", 0, fmt.Errorf("publish encrypted DR archive: %w", err)
	}
	return hex.EncodeToString(hasher.Sum(nil)), written.n, errors.Join(os.Remove(tmpName), secretkey.SyncDir(parent))
}

type countingWriter struct{ n int64 }

func (w *countingWriter) Write(p []byte) (int, error) { w.n += int64(len(p)); return len(p), nil }

func writeTarMembers(ctx context.Context, dst io.Writer, staging string, members []string) error {
	tw := tar.NewWriter(dst)
	for _, member := range members {
		if err := ctx.Err(); err != nil {
			return err
		}
		full := filepath.Join(staging, filepath.FromSlash(member))
		info, err := os.Lstat(full)
		if err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("invalid archive member %s", member)
		}
		if err := tw.WriteHeader(&tar.Header{
			Name: member, Mode: 0o600, Size: info.Size(), ModTime: info.ModTime().UTC(), Format: tar.FormatPAX,
		}); err != nil {
			return err
		}
		f, err := os.Open(full)
		if err != nil {
			return err
		}
		_, cErr := io.CopyN(tw, f, info.Size())
		if err := errors.Join(cErr, f.Close()); err != nil {
			return err
		}
	}
	return tw.Close()
}

func resolveTargets(opts targetOpts) (backup.Target, backup.Target, bool, error) {
	if opts.databaseURL != "" {
		hub, err := backup.MakeTarget("hub", opts.databaseURL, opts.hubContainer, "persona-postgres")
		if err != nil {
			return backup.Target{}, backup.Target{}, false, err
		}
		if opts.managerDatabaseURL == "" {
			// Explicit --database-url without --manager-database-url is strictly Hub-only:
			// never fall through to backup.Discover, which could load live or bundled manager.json.
			return hub, backup.Target{}, false, nil
		}
		mgr, err := backup.MakeTarget("manager", opts.managerDatabaseURL, opts.managerContainer, "persona-postgres")
		if err != nil {
			return backup.Target{}, backup.Target{}, false, err
		}
		if backup.SameDatabase(hub, mgr) {
			return backup.Target{}, backup.Target{}, false, errors.New("hub and manager database URLs must target separate databases")
		}
		return hub, mgr, true, nil
	}
	hub, mgr, err := backup.Discover(backup.Options{
		Home: opts.home, DatabaseURL: opts.databaseURL, ManagerDatabaseURL: opts.managerDatabaseURL,
		HubDockerContainer: opts.hubContainer, ManagerDockerContainer: opts.managerContainer, BundleHome: opts.bundleHome,
	})
	if err != nil {
		return backup.Target{}, backup.Target{}, false, err
	}
	return hub, mgr, true, nil
}

func redactCommandError(err error, tOpts targetOpts, key keySpec) error {
	if err == nil {
		return nil
	}
	extra := []string{tOpts.databaseURL, tOpts.managerDatabaseURL, identity.Getenv("PERSONA_DATABASE_URL")}
	if key.passphraseEnv != "" {
		if v := os.Getenv(key.passphraseEnv); v != "" {
			extra = append(extra, v)
		}
	}
	var targets []backup.Target
	if hub, mgr, hasMgr, rErr := resolveTargets(tOpts); rErr == nil {
		targets = append(targets, hub)
		if hasMgr {
			targets = append(targets, mgr)
		}
	}
	return errors.New(backup.RedactTarget(err.Error(), targets, extra...))
}

func writeFile0600(dst string, fn func(io.Writer) error) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	return errors.Join(fn(f), f.Sync(), f.Close())
}

func sha256File(p string) (string, int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), n, err
}
