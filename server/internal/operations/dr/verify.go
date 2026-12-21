package dr

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/operations/backup"
	"github.com/nwverse/persona/server/internal/secretkey"
)

type verifyOpts struct {
	targetOpts
	archive     string
	key         keySpec
	recordDrill bool
	operator    string
	timeout     time.Duration
}

type verifyResult struct {
	Archive        string   `json:"archive"`
	ArchiveSHA256  string   `json:"archive_sha256"`
	Databases      []string `json:"databases"`
	HubTailSeq     int64    `json:"hub_tail_seq"`
	ManagerTailSeq int64    `json:"manager_tail_seq,omitempty"`
	TableCountsOK  bool     `json:"table_counts_ok"`
	SealingKeyOK   bool     `json:"sealing_key_ok"`
	DrillRecorded  bool     `json:"drill_recorded,omitempty"`
}

func verifyArchive(ctx context.Context, opts verifyOpts) (verifyResult, error) {
	if opts.archive == "" {
		return verifyResult{}, errors.New("--archive is required")
	}
	if err := opts.key.verifyReadable(); err != nil {
		return verifyResult{}, err
	}
	if opts.timeout <= 0 {
		opts.timeout = defaultDRTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, opts.timeout)
	defer cancel()

	archiveFile, err := openArchive0600(opts.archive)
	if err != nil {
		return verifyResult{}, err
	}
	defer archiveFile.Close()

	tmpDir, err := os.MkdirTemp("", "persona-dr-verify-*")
	if err != nil {
		return verifyResult{}, err
	}
	defer os.RemoveAll(tmpDir)

	tarPath := filepath.Join(tmpDir, "archive.tar")
	archiveHash := sha256.New()
	if err := writeFile0600(tarPath, func(w io.Writer) error {
		_, dErr := decryptStream(w, io.TeeReader(archiveFile, archiveHash), opts.key)
		return dErr
	}); err != nil {
		return verifyResult{}, err
	}
	res := verifyResult{Archive: opts.archive, ArchiveSHA256: hex.EncodeToString(archiveHash.Sum(nil))}

	extracted := filepath.Join(tmpDir, "extracted")
	manifest, err := extractAndVerifyTar(tarPath, extracted)
	if err != nil {
		return verifyResult{}, err
	}
	_ = os.Remove(tarPath)
	if err := verifyBundledKeyFingerprints(extracted, manifest); err != nil {
		return verifyResult{}, err
	}

	tOpts := opts.targetOpts
	if tOpts.databaseURL == "" {
		tOpts.bundleHome = extracted
	}
	hubTarget, mgrTarget, hasMgr, err := resolveTargets(tOpts)
	if err != nil {
		return verifyResult{}, err
	}
	if manifest.Manager != nil && !hasMgr {
		return verifyResult{}, errors.New("archive includes manager database; pass --manager-database-url")
	}
	if err := backup.CheckClient(hubTarget, "pg_restore"); err != nil {
		return verifyResult{}, err
	}
	if manifest.Manager != nil {
		if err := backup.CheckClient(mgrTarget, "pg_restore"); err != nil {
			return verifyResult{}, err
		}
	}

	var vErr error
	if err := verifyOneDatabase(ctx, hubTarget, extracted, manifest.Hub, ""); err != nil {
		vErr = err
	} else {
		res.Databases = append(res.Databases, "hub")
		res.HubTailSeq = manifest.Hub.Watermark.TailSeq
	}
	if vErr == nil && manifest.Manager != nil {
		mgrKey := ""
		if manifest.ManagerKeyFingerprint != "" {
			mgrKey = filepath.Join(extracted, filepath.FromSlash(drMgrKeyName))
		}
		if err := verifyOneDatabase(ctx, mgrTarget, extracted, *manifest.Manager, mgrKey); err != nil {
			vErr = err
		} else {
			res.Databases = append(res.Databases, "manager")
			res.ManagerTailSeq = manifest.Manager.Watermark.TailSeq
		}
	}
	if vErr != nil {
		if opts.recordDrill {
			drillCtx, drillCancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			detail := buildDrillDetail(res, redactCommandError(vErr, tOpts, opts.key).Error())
			_ = recordDrillEvents(drillCtx, hubTarget, mgrTarget, manifest.Manager != nil, db.DREventOutcomeFailed, opts.operator, detail)
			drillCancel()
		}
		return verifyResult{}, vErr
	}
	res.TableCountsOK, res.SealingKeyOK = true, true
	if opts.recordDrill {
		if err := recordDrillEvents(ctx, hubTarget, mgrTarget, manifest.Manager != nil, db.DREventOutcomeOK, opts.operator, buildDrillDetail(res, "")); err != nil {
			return verifyResult{}, fmt.Errorf("verification succeeded, but recording drill event failed: %w", err)
		}
		res.DrillRecorded = true
	}
	return res, nil
}

func openArchive0600(archivePath string) (*os.File, error) {
	info, err := os.Lstat(archivePath)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0) {
		return nil, errors.New("DR archive must be a regular mode-0600 file")
	}
	f, err := os.Open(archivePath)
	if err != nil {
		return nil, err
	}
	opened, sErr := f.Stat()
	if sErr != nil || !os.SameFile(info, opened) || !opened.Mode().IsRegular() ||
		(runtime.GOOS != "windows" && opened.Mode().Perm()&0o077 != 0) {
		_ = f.Close()
		return nil, errors.New("DR archive changed or has unsafe permissions while opening")
	}
	return f, nil
}

func extractAndVerifyTar(tarPath, dstDir string) (*drManifest, error) {
	f, err := os.Open(tarPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	tr := tar.NewReader(f)
	var manifest *drManifest
	expected := map[string]drFileEntry{}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read DR archive tar: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			return nil, fmt.Errorf("DR archive contains non-regular member %q", hdr.Name)
		}
		for k := range hdr.PAXRecords {
			if strings.HasPrefix(k, "GNU.sparse.") {
				return nil, fmt.Errorf("DR archive contains sparse member %q", hdr.Name)
			}
		}
		if hdr.Name == drManifestName {
			if manifest != nil || hdr.Size > drMaxManifestLen {
				return nil, errors.New("duplicate or oversized DR manifest")
			}
			raw, err := io.ReadAll(io.LimitReader(tr, hdr.Size))
			if err != nil || int64(len(raw)) != hdr.Size {
				return nil, errors.New("failed to read DR manifest")
			}
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.DisallowUnknownFields()
			var m drManifest
			var trailing any
			if err := dec.Decode(&m); err != nil || !errors.Is(dec.Decode(&trailing), io.EOF) || m.validate() != nil {
				return nil, errors.New("invalid DR manifest")
			}
			manifest = &m
			for _, e := range m.Files {
				expected[e.Path] = e
			}
			continue
		}
		entry, ok := expected[hdr.Name]
		if manifest == nil || !ok || hdr.Size != entry.Size || hdr.Mode != int64(entry.Mode) {
			return nil, fmt.Errorf("unexpected or mismatched DR archive member %q", hdr.Name)
		}
		delete(expected, hdr.Name)
		if err := writeFile0600(filepath.Join(dstDir, filepath.FromSlash(entry.Path)), func(w io.Writer) error {
			h := sha256.New()
			if _, err := io.CopyN(io.MultiWriter(w, h), tr, entry.Size); err != nil {
				return err
			}
			if hex.EncodeToString(h.Sum(nil)) != entry.SHA256 {
				return fmt.Errorf("SHA-256 mismatch for %s", entry.Path)
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}
	if manifest == nil || len(expected) > 0 {
		return nil, errors.New("DR archive is missing manifest or listed members")
	}
	return manifest, nil
}

func verifyBundledKeyFingerprints(extracted string, m *drManifest) error {
	for _, pair := range [][2]string{{drHubKeyName, m.HubKeyFingerprint}, {drMgrKeyName, m.ManagerKeyFingerprint}} {
		if pair[1] == "" {
			continue
		}
		raw, err := secretkey.ReadKey(filepath.Join(extracted, filepath.FromSlash(pair[0])))
		if err != nil {
			return err
		}
		fp := secretkey.Fingerprint(raw)
		clear(raw)
		if fp != pair[1] {
			return fmt.Errorf("%s fingerprint mismatch", pair[0])
		}
	}
	if m.Manager != nil && m.Manager.Watermark.SealingKey != "" && m.ManagerKeyFingerprint != "" &&
		m.Manager.Watermark.SealingKey != m.ManagerKeyFingerprint {
		return errors.New("manager sealing_key_fingerprint does not match bundled secret.key")
	}
	return nil
}

func verifyOneDatabase(ctx context.Context, target backup.Target, extracted string, entry drDatabaseEntry, mgrKeyPath string) (retErr error) {
	var rb [6]byte
	if _, err := io.ReadFull(rand.Reader, rb[:]); err != nil {
		return err
	}
	tempDB := "persona_dr_verify_" + entry.Part + "_" + hex.EncodeToString(rb[:])
	if err := backup.CreateDatabase(ctx, target, tempDB); err != nil {
		return err
	}
	defer func() {
		dCtx, dCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer dCancel()
		if dErr := backup.DropDatabase(dCtx, target, tempDB); dErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("drop temporary verification database %s: %w", tempDB, dErr))
		}
	}()
	if err := backup.RestoreFile(ctx, target, tempDB, filepath.Join(extracted, filepath.FromSlash(entry.DumpPath))); err != nil {
		return fmt.Errorf("restore %s dump: %w", entry.Part, err)
	}
	conn, err := backup.Connect(ctx, target, tempDB, "personad-dr-verify")
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()

	var restored db.DRWatermark
	if err := pgx.BeginTxFunc(ctx, conn, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var rErr error
		restored, rErr = db.ReadDRWatermarkTx(ctx, tx, entry.Part)
		return rErr
	}); err != nil {
		return err
	}
	if err := compareWatermarks(entry.Watermark, restored); err != nil {
		return fmt.Errorf("%s watermark verification failed: %w", entry.Part, err)
	}
	if entry.Part == "manager" {
		return verifyManagerSealingKey(ctx, conn, mgrKeyPath, restored.SealingKey)
	}
	return nil
}

func verifyManagerSealingKey(ctx context.Context, conn *pgx.Conn, keyPath, dbFP string) error {
	if keyPath == "" {
		if dbFP != "" {
			return errors.New("restored manager database has a sealing_key, but archive has no bundled manager secret.key")
		}
		sealed, err := db.BackupSealedValues(ctx, conn)
		if err != nil {
			return err
		}
		if len(sealed) > 0 {
			return fmt.Errorf("restored manager database contains %d sealed value(s), but archive has no bundled manager secret.key", len(sealed))
		}
		return nil
	}
	key, err := secretkey.ReadKey(keyPath)
	if err != nil {
		return err
	}
	defer clear(key)
	prev, pErr := secretkey.ReadKeys(secretkey.PrevPath(keyPath))
	if pErr != nil && !errors.Is(pErr, os.ErrNotExist) {
		return fmt.Errorf("read bundled manager secret.key.prev: %w", pErr)
	}
	defer func() {
		for _, pk := range prev {
			clear(pk)
		}
	}()
	if dbFP != "" && secretkey.Fingerprint(key) != dbFP {
		return errors.New("bundled manager secret.key does not match restored sealing_key fingerprint")
	}
	sealed, err := db.BackupSealedValues(ctx, conn)
	if err != nil || len(sealed) == 0 {
		return err
	}
	keys := append([][]byte{key}, prev...)
	for i, sv := range sealed {
		ok := false
		for _, k := range keys {
			if _, oErr := secretkey.OpenWithAAD(k, sv.Sealed, sv.AAD); oErr == nil {
				ok = true
				break
			}
		}
		if !ok {
			return fmt.Errorf("bundled manager secret.key cannot decrypt sealed value #%d", i+1)
		}
	}
	return nil
}

func compareWatermarks(want, got db.DRWatermark) error {
	for _, chk := range []struct {
		name       string
		wVal, gVal int64
	}{
		{"tail_seq", want.TailSeq, got.TailSeq},
		{"schema_migrations", want.SchemaCount, got.SchemaCount},
		{"mesh_term", want.MeshTerm, got.MeshTerm},
		{"max_bus_epoch", want.MaxBusEpoch, got.MaxBusEpoch},
		{"max_writer_epoch", want.MaxWriterEpoch, got.MaxWriterEpoch},
		{"lease_epoch", want.LeaseEpoch, got.LeaseEpoch},
	} {
		if chk.wVal != chk.gVal {
			return fmt.Errorf("%s mismatch: manifest=%d restored=%d", chk.name, chk.wVal, chk.gVal)
		}
	}
	if want.SealingKey != got.SealingKey {
		return fmt.Errorf("sealing_key mismatch: manifest=%q restored=%q", want.SealingKey, got.SealingKey)
	}
	seen := map[string]bool{}
	for k := range want.TableRows {
		seen[k] = true
	}
	for k := range got.TableRows {
		seen[k] = true
	}
	keys := make([]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		w, wOK := want.TableRows[k]
		g, gOK := got.TableRows[k]
		if !wOK || !gOK || w != g {
			return fmt.Errorf("table %s row count mismatch: manifest=%d(%t) restored=%d(%t)", k, w, wOK, g, gOK)
		}
	}
	return nil
}

func buildDrillDetail(res verifyResult, failure string) []byte {
	b, err := json.Marshal(struct {
		ArchiveSHA256  string   `json:"archive_sha256"`
		Databases      []string `json:"databases,omitempty"`
		HubTailSeq     int64    `json:"hub_tail_seq,omitempty"`
		ManagerTailSeq int64    `json:"manager_tail_seq,omitempty"`
		Failure        string   `json:"failure,omitempty"`
	}{res.ArchiveSHA256, res.Databases, res.HubTailSeq, res.ManagerTailSeq, failure})
	if err != nil {
		return []byte(`{}`)
	}
	return b
}

func recordDrillEvents(ctx context.Context, hub, mgr backup.Target, hasMgr bool, outcome, operator string, detail []byte) error {
	targets := []backup.Target{hub}
	if hasMgr {
		targets = append(targets, mgr)
	}
	for _, t := range targets {
		eTable, err := db.DREventsTable(t.Part)
		if err != nil {
			return err
		}
		conn, err := backup.Connect(ctx, t, t.Database, "personad-dr-verify")
		if err != nil {
			return err
		}
		_, execErr := conn.Exec(ctx, `INSERT INTO `+eTable+` (kind, outcome, promote_ref, operator, detail)
			VALUES ($1, $2, '', $3, $4::jsonb)`, db.DREventKindVerify, outcome, operator, detail)
		_ = conn.Close(context.WithoutCancel(ctx))
		if execErr != nil {
			return fmt.Errorf("record verify drill on %s: %w", t.Part, execErr)
		}
	}
	return nil
}
