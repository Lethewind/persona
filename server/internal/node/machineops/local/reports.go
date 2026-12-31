package local

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// The reports the health page lists and deletes (docs/assistant/health.md"Checkup reports"): what is in reports/, an original with the
// .md record the health conversation wrote beside it, or a record alone (a photo sent in a conversation has no original).

const HealthRecordExt = ".md"

var uploadStamp = regexp.MustCompile(`-\d{8}-\d{6}(?:-\d+)?$`)

// reportFiles reads dir's plain files; a part file still uploading (dot-named), a link or a folder is not a report.
func reportFiles(dir string) (map[string]fs.FileInfo, error) {
	ents, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	files := map[string]fs.FileInfo{}
	for _, e := range ents {
		if !e.Type().IsRegular() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		info, err := e.Info()
		if err != nil { // removed since the listing
			continue
		}
		files[e.Name()] = info
	}
	return files, nil
}

// ListHealthReports lists dir's reports, the newest first; a missing dir has none.
func ListHealthReports(dir string) ([]proto.HealthReport, error) {
	files, err := reportFiles(dir)
	if err != nil {
		return nil, err
	}
	out := []proto.HealthReport{}
	paired := map[string]bool{}
	for name, info := range files {
		if filepath.Ext(name) == HealthRecordExt {
			continue
		}
		r := proto.HealthReport{Name: name, Title: healthReportTitle(name), Path: filepath.Join(dir, name), Size: info.Size(), ModifiedAt: info.ModTime()}
		record := strings.TrimSuffix(name, filepath.Ext(name)) + HealthRecordExt
		if _, ok := files[record]; ok {
			r.RecordPath = filepath.Join(dir, record)
			paired[record] = true
		}
		out = append(out, r)
	}
	for name, info := range files {
		if filepath.Ext(name) == HealthRecordExt && !paired[name] {
			out = append(out, proto.HealthReport{Name: name, Title: healthReportTitle(name), RecordPath: filepath.Join(dir, name), Size: info.Size(), ModifiedAt: info.ModTime()})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].ModifiedAt.Equal(out[j].ModifiedAt) {
			return out[i].ModifiedAt.After(out[j].ModifiedAt)
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// DeleteHealthReport removes a report (a Name from the list): for good, not to a trash, because the point is that it is
// gone. Its record goes with it, unless another original shares the stem. One already gone is not an error: another
// device may have deleted it first. name is one file in dir, never a path.
func DeleteHealthReport(dir, name string) error {
	if name == "" || name != filepath.Base(name) || strings.ContainsAny(name, `/\`) || strings.HasPrefix(name, ".") {
		return fmt.Errorf("bad report name")
	}
	files, err := reportFiles(dir)
	if err != nil {
		return err
	}
	if _, ok := files[name]; !ok {
		if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
			return fmt.Errorf("not a report") // a link or a folder, which the list never shows
		}
		return nil
	}
	gone := []string{name}
	if ext := filepath.Ext(name); ext != HealthRecordExt {
		stem := strings.TrimSuffix(name, ext)
		shared := false
		for other := range files {
			if other != name && filepath.Ext(other) != HealthRecordExt && strings.TrimSuffix(other, filepath.Ext(other)) == stem {
				shared = true
			}
		}
		if _, ok := files[stem+HealthRecordExt]; ok && !shared {
			gone = append(gone, stem+HealthRecordExt)
		}
	}
	for _, f := range gone {
		if err := os.Remove(filepath.Join(dir, f)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// HealthReportsDir is where the built-in health space's reports are kept.
func HealthReportsDir(home string) string {
	return filepath.Join(identity.HealthDir(home), "reports")
}

// HealthReportsDirOf resolves another manager's health space directory. "" is
// the built-in manager; other names are rejected.
func HealthReportsDirOf(home, space string) (string, error) {
	if space == "" {
		return HealthReportsDir(home), nil
	}
	if space == identity.SpaceHealth || !identity.IsManagerDirName(space, identity.SpaceHealth) {
		return "", fmt.Errorf("bad health space %q", space)
	}
	return filepath.Join(filepath.Dir(identity.HealthDir(home)), space, "reports"), nil
}

// healthReportTitle strips the upload timestamp suffix for display.
func healthReportTitle(name string) string {
	stem := strings.TrimSuffix(name, filepath.Ext(name))
	if found := uploadStamp.FindStringSubmatch(stem); found != nil {
		if title := strings.TrimSuffix(stem, found[0]); title != "" {
			return title
		}
	}
	return stem
}

// ReportsCall serves health.reports.list and health.reports.delete for the health space named by health_dir (""
// the built-in manager's; another manager's space is echoed back by HealthReportsDirOf).
func ReportsCall(home string, logf func(string, ...any), method string, params json.RawMessage) (any, error) {
	var p struct {
		Name      string `json:"name"`
		HealthDir string `json:"health_dir"`
	}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, fmt.Errorf("bad params: %w", err)
		}
	}
	dir, err := HealthReportsDirOf(home, p.HealthDir)
	if err != nil {
		return nil, err
	}
	if method == "health.reports.list" {
		list, err := ListHealthReports(dir)
		if err != nil {
			return nil, err
		}
		return proto.HealthReports{Reports: list, HealthDir: p.HealthDir}, nil
	}
	if err := DeleteHealthReport(dir, p.Name); err != nil {
		return nil, err
	}
	if logf != nil {
		logf("health report deleted")
	}
	out := map[string]any{"ok": true}
	if p.HealthDir != "" {
		out["health_dir"] = p.HealthDir
	}
	return out, nil
}
