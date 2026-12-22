package writers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/extensions/recording/kbport"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

func TestMinutesReferencedMaterialLocalizedHeadings(t *testing.T) {
	start := time.Date(2026, 11, 10, 14, 0, 0, 0, goldenZone)
	for lang, wantHeading := range map[string]string{
		"en":      "## Referenced material",
		"zh-Hans": "## 引用材料",
		"ja":      "## 参照資料",
	} {
		m := &Minutes{
			Title:    "Sync",
			When:     "2026-11-10 14:00–14:10",
			Language: lang,
			Points:   []MinutesPoint{{Text: "Reviewed spec", At: 10, Artifact: 1}},
			References: []MinutesReference{
				{N: 1, Kind: recordingwire.ArtifactDoc, Title: "Spec", URL: "https://docs.example.com/docx/spec", Sharer: "Alice", Cited: true},
			},
		}
		md := renderMinutes(m, start, goldenZone)
		if !strings.Contains(md, wantHeading) {
			t.Errorf("lang %s: markdown lacks %q:\n%s", lang, wantHeading, md)
		}
		if !strings.Contains(md, "[Spec](https://docs.example.com/docx/spec)") {
			t.Errorf("lang %s: markdown lacks doc link:\n%s", lang, md)
		}
	}
}

type artifactForwardedKBDoc struct {
	kbport.Store
	dir   string
	files *sync.RWMutex
}

func (d *artifactForwardedKBDoc) ReadBook(_ context.Context, id kbdoc.DomainID, book kbdoc.BookName) (kbdoc.BookPatch, error) {
	if book != kbdoc.BookArtifacts {
		return kbdoc.BookPatch{}, &kbdoc.Error{Code: kbdoc.CodeInvalidParams, Field: "book"}
	}
	d.files.RLock()
	defer d.files.RUnlock()
	raw, err := os.ReadFile(filepath.Join(d.dir, string(id), artifactsBookName))
	if errors.Is(err, os.ErrNotExist) {
		return kbdoc.BookPatch{}, &kbdoc.Error{Code: kbdoc.CodeNotFound, Field: "book"}
	}
	if err != nil {
		return kbdoc.BookPatch{}, &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: err.Error()}
	}
	return kbdoc.BookPatch{Book: book, Data: raw}, nil
}

func (d *artifactForwardedKBDoc) ReadPart(_ context.Context, _ kbdoc.DomainID, _ kbdoc.DocKind) (kbdoc.DocPart, error) {
	return kbdoc.DocPart{}, &kbdoc.Error{Code: kbdoc.CodeNotFound, Field: "part"}
}

type artifactForwardedCore struct {
	recordingwire.Core
	dir       string
	tombstone bool
	readOnly  bool
	rec       *Recording
	onZone    func()

	mu       sync.Mutex
	putCount int
}

func (c *artifactForwardedCore) Zone() *time.Location {
	if c.onZone != nil {
		c.onZone()
	}
	return time.UTC
}

func (c *artifactForwardedCore) ReadOnly() bool { return c.readOnly }
func (c *artifactForwardedCore) Tombstoned(recordingwire.ID) bool {
	return c.tombstone
}

func (c *artifactForwardedCore) Recording(id recordingwire.ID) (*Recording, bool) {
	if c.tombstone || c.rec == nil || c.rec.ID != id {
		return nil, false
	}
	r := *c.rec
	return &r, true
}

func (c *artifactForwardedCore) Path(id recordingwire.ID, f recordingwire.File) string {
	return filepath.Join(c.dir, string(id), string(f))
}

func (c *artifactForwardedCore) WriteDurable(path string, data []byte) error {
	return os.WriteFile(path, data, 0o600)
}

func (c *artifactForwardedCore) MeetingChanged(recordingwire.ID, []recordingwire.MeetingPart) {}

func (c *artifactForwardedCore) PutArtifactBook(id recordingwire.ID, b *recordingwire.ArtifactBook, _ time.Time, _ *time.Location) error {
	raw, err := json.Marshal(b)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(c.dir, string(id), artifactsBookName), append(raw, '\n'), 0o600); err != nil {
		return err
	}
	c.mu.Lock()
	c.putCount++
	c.mu.Unlock()
	return nil
}

func (c *artifactForwardedCore) puts() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.putCount
}

func newArtifactForwardedEngine(t *testing.T, core *artifactForwardedCore, files *sync.RWMutex) *engine {
	t.Helper()
	var recMu sync.Mutex
	return &engine{
		Store: &store{
			core:       core,
			kb:         &artifactForwardedKBDoc{dir: core.dir, files: files},
			recMu:      &recMu,
			recFilesMu: filesLock{Locker: files, read: files.RLocker()},
		},
	}
}

func writeArtifactBookFile(t *testing.T, dir, id string, b recordingwire.ArtifactBook) {
	t.Helper()
	recDir := filepath.Join(dir, id)
	if err := os.MkdirAll(recDir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(recDir, artifactsBookName), append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeRecordingMetaFile(t *testing.T, dir, id string) {
	t.Helper()
	recDir := filepath.Join(dir, id)
	if err := os.MkdirAll(recDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(recDir, "meta.json"), []byte(`{"id":"`+id+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readArtifactBookFile(t *testing.T, dir, id string) recordingwire.ArtifactBook {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, id, artifactsBookName))
	if err != nil {
		t.Fatal(err)
	}
	var got recordingwire.ArtifactBook
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestArtifactForwardedSerializesWithConcurrentBookUpdate(t *testing.T) {
	const id = "3c8e2a10-4444-4bbb-8ccc-111122223333"
	start := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

	t.Run("preserves book update committed before files lock", func(t *testing.T) {
		var files sync.RWMutex
		dir := t.TempDir()
		writeRecordingMetaFile(t, dir, id)
		writeArtifactBookFile(t, dir, id, recordingwire.ArtifactBook{
			Next: 2,
			Rev:  1,
			Artifacts: []recordingwire.StoredArtifact{{
				N:          1,
				ID:         "share:sh1",
				Kind:       recordingwire.ArtifactDoc,
				Source:     recordingwire.ArtifactSourceMagicShare,
				Title:      "Spec",
				Content:    "v1",
				Version:    1,
				RoomQueued: true,
			}},
		})

		var once sync.Once
		core := &artifactForwardedCore{
			dir: dir,
			rec: &Recording{ID: recordingwire.ID(id), Kind: RecordingMeeting, StartedAt: start},
			onZone: func() {
				once.Do(func() {
					// Simulate KBDoc.UpdateBook(BookArtifacts), which serializes solely on files.Lock()
					// and upgrades artifact 1 to v2 while adding artifact 2.
					files.Lock()
					defer files.Unlock()
					p := filepath.Join(dir, id, artifactsBookName)
					raw, err := os.ReadFile(p)
					if err != nil {
						t.Errorf("read artifacts.json: %v", err)
						return
					}
					var b recordingwire.ArtifactBook
					if err := json.Unmarshal(raw, &b); err != nil {
						t.Errorf("decode artifacts.json: %v", err)
						return
					}
					b.Artifacts[0].Content = "v2"
					b.Artifacts[0].Version = 2
					b.Artifacts[0].RoomQueued = true
					b.Artifacts = append(b.Artifacts, recordingwire.StoredArtifact{
						N:          2,
						ID:         "share:sh2",
						Kind:       recordingwire.ArtifactDoc,
						Source:     recordingwire.ArtifactSourceMagicShare,
						Title:      "Notes",
						Content:    "added concurrently",
						Version:    1,
						RoomQueued: true,
					})
					b.Next = 3
					b.Rev++
					out, err := json.Marshal(b)
					if err != nil {
						t.Errorf("marshal artifacts.json: %v", err)
						return
					}
					if err := os.WriteFile(p, append(out, '\n'), 0o600); err != nil {
						t.Errorf("write artifacts.json: %v", err)
					}
				})
			},
		}
		e := newArtifactForwardedEngine(t, core, &files)

		if err := e.ArtifactForwarded(id, 1, 1); err != nil {
			t.Fatalf("ArtifactForwarded: %v", err)
		}

		got := readArtifactBookFile(t, dir, id)
		if got.Rev != 2 {
			t.Fatalf("final rev = %d, want 2: concurrent book update was overwritten", got.Rev)
		}
		if len(got.Artifacts) != 2 {
			t.Fatalf("artifacts len = %d, want 2: concurrent artifact addition was lost", len(got.Artifacts))
		}
		a1 := got.Artifacts[0]
		if a1.Version != 2 || a1.Content != "v2" {
			t.Fatalf("artifact 1 = (version=%d content=%q), want (2, %q)", a1.Version, a1.Content, "v2")
		}
		if a1.RoomSentVersion != 1 || !a1.RoomQueued {
			t.Fatalf("artifact 1 room state = (sent=%d queued=%v), want (1, true)", a1.RoomSentVersion, a1.RoomQueued)
		}
		if got.Artifacts[1].N != 2 || got.Artifacts[1].Title != "Notes" {
			t.Fatalf("artifact 2 = %+v, want N=2 Title=Notes", got.Artifacts[1])
		}
	})

	t.Run("serializes concurrent updates under race detector", func(t *testing.T) {
		var files sync.RWMutex
		dir := t.TempDir()
		writeRecordingMetaFile(t, dir, id)
		writeArtifactBookFile(t, dir, id, recordingwire.ArtifactBook{
			Next: 2,
			Rev:  0,
			Artifacts: []recordingwire.StoredArtifact{{
				N:          1,
				ID:         "share:sh1",
				Kind:       recordingwire.ArtifactDoc,
				Source:     recordingwire.ArtifactSourceMagicShare,
				Title:      "Spec",
				Content:    "v1",
				Version:    1,
				RoomQueued: true,
			}},
		})
		core := &artifactForwardedCore{
			dir: dir,
			rec: &Recording{ID: recordingwire.ID(id), Kind: RecordingMeeting, StartedAt: start},
		}
		e := newArtifactForwardedEngine(t, core, &files)

		const forwards, updates = 24, 24
		var wg sync.WaitGroup
		errs := make(chan error, forwards+updates)
		for range forwards {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := e.ArtifactForwarded(id, 1, 1); err != nil {
					errs <- err
				}
			}()
		}
		for range updates {
			wg.Add(1)
			go func() {
				defer wg.Done()
				files.Lock()
				defer files.Unlock()
				p := filepath.Join(dir, id, artifactsBookName)
				raw, err := os.ReadFile(p)
				if err != nil {
					errs <- err
					return
				}
				var b recordingwire.ArtifactBook
				if err := json.Unmarshal(raw, &b); err != nil {
					errs <- err
					return
				}
				b.Rev++
				out, err := json.Marshal(b)
				if err != nil {
					errs <- err
					return
				}
				if err := os.WriteFile(p, append(out, '\n'), 0o600); err != nil {
					errs <- err
				}
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatalf("concurrent operation: %v", err)
		}

		got := readArtifactBookFile(t, dir, id)
		if got.Rev != updates {
			t.Fatalf("final rev = %d, want %d: concurrent book update was lost", got.Rev, updates)
		}
		if len(got.Artifacts) != 1 || got.Artifacts[0].RoomSentVersion != 1 || got.Artifacts[0].RoomQueued {
			t.Fatalf("artifact state = %+v, want RoomSentVersion=1 RoomQueued=false", got.Artifacts)
		}
	})
}

func TestArtifactForwardedGuardsDeletedAndMissingRecording(t *testing.T) {
	const id = "5d9f3b21-5555-4ccc-9ddd-444455556666"
	start := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

	t.Run("tombstoned recording returns ErrRecordingDeleted", func(t *testing.T) {
		var files sync.RWMutex
		dir := t.TempDir()
		writeRecordingMetaFile(t, dir, id)
		writeArtifactBookFile(t, dir, id, recordingwire.ArtifactBook{
			Next:      2,
			Rev:       1,
			Artifacts: []recordingwire.StoredArtifact{{N: 1, ID: "share:sh1", Version: 1, RoomQueued: true}},
		})
		core := &artifactForwardedCore{
			dir:       dir,
			tombstone: true,
			rec:       &Recording{ID: recordingwire.ID(id), Kind: RecordingMeeting, StartedAt: start},
		}
		e := newArtifactForwardedEngine(t, core, &files)

		err := e.ArtifactForwarded(id, 1, 1)
		if !errors.Is(err, ErrRecordingDeleted) {
			t.Fatalf("ArtifactForwarded on tombstoned recording = %v, want ErrRecordingDeleted", err)
		}
		if core.puts() != 0 {
			t.Fatalf("must not write book for tombstoned recording: puts=%d", core.puts())
		}
	})

	t.Run("missing meta.json returns ErrNotFound without writing", func(t *testing.T) {
		var files sync.RWMutex
		dir := t.TempDir()
		// Book exists on disk and core.rec is non-nil, but meta.json is gone (recording removed).
		writeArtifactBookFile(t, dir, id, recordingwire.ArtifactBook{
			Next:      2,
			Rev:       1,
			Artifacts: []recordingwire.StoredArtifact{{N: 1, ID: "share:sh1", Version: 1, RoomQueued: true}},
		})
		core := &artifactForwardedCore{
			dir: dir,
			rec: &Recording{ID: recordingwire.ID(id), Kind: RecordingMeeting, StartedAt: start},
		}
		e := newArtifactForwardedEngine(t, core, &files)

		err := e.ArtifactForwarded(id, 1, 1)
		if !errors.Is(err, ErrNotFound) {
			t.Fatalf("ArtifactForwarded with missing meta.json = %v, want ErrNotFound", err)
		}
		if core.puts() != 0 {
			t.Fatalf("must not write book when meta.json is absent: puts=%d", core.puts())
		}
	})

	t.Run("corrupt book fails closed", func(t *testing.T) {
		var files sync.RWMutex
		dir := t.TempDir()
		writeRecordingMetaFile(t, dir, id)
		if err := os.WriteFile(filepath.Join(dir, id, artifactsBookName), []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		core := &artifactForwardedCore{
			dir: dir,
			rec: &Recording{ID: recordingwire.ID(id), Kind: RecordingMeeting, StartedAt: start},
		}
		e := newArtifactForwardedEngine(t, core, &files)

		if err := e.ArtifactForwarded(id, 1, 1); err == nil {
			t.Fatal("ArtifactForwarded with corrupt book must fail closed, got nil")
		}
		if core.puts() != 0 {
			t.Fatalf("must not overwrite corrupt book: puts=%d", core.puts())
		}
	})
}

func tinyTestPNG(t *testing.T, v uint8) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, 2, 2))
	img.Pix[0] = v
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestArtifactUpsertSerializesWithConcurrentBookUpdate(t *testing.T) {
	const id = "8a3c6e54-8888-4fff-8aaa-111133335555"
	start := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

	t.Run("allocates next number and preserves artifact added concurrently before files lock", func(t *testing.T) {
		var files sync.RWMutex
		dir := t.TempDir()
		writeRecordingMetaFile(t, dir, id)
		img1 := tinyTestPNG(t, 1)
		img2 := tinyTestPNG(t, 2)

		var once sync.Once
		core := &artifactForwardedCore{
			dir: dir,
			rec: &Recording{ID: recordingwire.ID(id), Kind: RecordingMeeting, StartedAt: start},
			onZone: func() {
				once.Do(func() {
					// Simulate KBDoc.UpdateBook(BookArtifacts) adding artifact 1 concurrently.
					files.Lock()
					defer files.Unlock()
					attDir := filepath.Join(dir, id, photosDir)
					if err := os.MkdirAll(attDir, 0o700); err != nil {
						t.Errorf("mkdir attachments: %v", err)
						return
					}
					if err := os.WriteFile(filepath.Join(attDir, "a1.png"), img1, 0o600); err != nil {
						t.Errorf("write a1.png: %v", err)
						return
					}
					b := recordingwire.ArtifactBook{
						Next: 2,
						Rev:  1,
						Artifacts: []recordingwire.StoredArtifact{{
							N:        1,
							ID:       "chat_img:m1:k1",
							Kind:     recordingwire.ArtifactImage,
							Source:   recordingwire.ArtifactSourceChat,
							Title:    "Chart 1",
							HasImage: true,
							Mime:     PhotoPNG,
							Width:    2,
							Height:   2,
							Version:  1,
						}},
					}
					out, err := json.Marshal(b)
					if err != nil {
						t.Errorf("marshal artifacts.json: %v", err)
						return
					}
					if err := os.WriteFile(filepath.Join(dir, id, artifactsBookName), append(out, '\n'), 0o600); err != nil {
						t.Errorf("write artifacts.json: %v", err)
					}
				})
			},
		}
		e := newArtifactForwardedEngine(t, core, &files)

		art, material, err := e.ArtifactUpsert(id, ArtifactUpsert{
			ID:        "chat_img:m2:k2",
			Kind:      recordingwire.ArtifactImage,
			Source:    recordingwire.ArtifactSourceChat,
			Title:     "Chart 2",
			ImageData: img2,
			Mime:      PhotoPNG,
			Width:     2,
			Height:    2,
		})
		if err != nil || !material {
			t.Fatalf("ArtifactUpsert: material=%v err=%v", material, err)
		}
		if art.N != 2 {
			t.Fatalf("art.N = %d, want 2 (collided with concurrently added artifact 1)", art.N)
		}

		got := readArtifactBookFile(t, dir, id)
		if got.Rev != 2 || got.Next != 3 || len(got.Artifacts) != 2 {
			t.Fatalf("book = rev:%d next:%d len:%d, want (2, 3, 2)", got.Rev, got.Next, len(got.Artifacts))
		}
		gotImg1, err := os.ReadFile(filepath.Join(dir, id, photosDir, "a1.png"))
		if err != nil || !bytes.Equal(gotImg1, img1) {
			t.Fatalf("a1.png overwritten or missing: len=%d err=%v", len(gotImg1), err)
		}
		gotImg2, err := os.ReadFile(filepath.Join(dir, id, photosDir, "a2.png"))
		if err != nil || !bytes.Equal(gotImg2, img2) {
			t.Fatalf("a2.png missing or wrong content: len=%d err=%v", len(gotImg2), err)
		}
	})

	t.Run("merges into matching artifact committed concurrently before files lock", func(t *testing.T) {
		var files sync.RWMutex
		dir := t.TempDir()
		writeRecordingMetaFile(t, dir, id)

		var once sync.Once
		core := &artifactForwardedCore{
			dir: dir,
			rec: &Recording{ID: recordingwire.ID(id), Kind: RecordingMeeting, StartedAt: start},
			onZone: func() {
				once.Do(func() {
					files.Lock()
					defer files.Unlock()
					b := recordingwire.ArtifactBook{
						Next: 2,
						Rev:  1,
						Artifacts: []recordingwire.StoredArtifact{{
							N:       1,
							ID:      "share:sh1",
							Kind:    recordingwire.ArtifactDoc,
							Source:  recordingwire.ArtifactSourceMagicShare,
							ShareID: "sh1",
							Title:   "Concurrent Title",
							Content: "v1",
							Version: 1,
						}},
					}
					out, err := json.Marshal(b)
					if err != nil {
						t.Errorf("marshal artifacts.json: %v", err)
						return
					}
					if err := os.WriteFile(filepath.Join(dir, id, artifactsBookName), append(out, '\n'), 0o600); err != nil {
						t.Errorf("write artifacts.json: %v", err)
					}
				})
			},
		}
		e := newArtifactForwardedEngine(t, core, &files)

		art, material, err := e.ArtifactUpsert(id, ArtifactUpsert{
			ID:      "share:sh1",
			Kind:    recordingwire.ArtifactDoc,
			Source:  recordingwire.ArtifactSourceMagicShare,
			ShareID: "sh1",
			Content: "v2",
		})
		if err != nil || !material {
			t.Fatalf("ArtifactUpsert merge: material=%v err=%v", material, err)
		}
		got := readArtifactBookFile(t, dir, id)
		if got.Rev != 2 || len(got.Artifacts) != 1 {
			t.Fatalf("book = rev:%d len:%d, want (2, 1)", got.Rev, len(got.Artifacts))
		}
		if art.N != 1 || got.Artifacts[0].Title != "Concurrent Title" || got.Artifacts[0].Content != "v2" || got.Artifacts[0].Version != 2 {
			t.Fatalf("merged artifact = %+v, want N=1 Title=%q Content=%q Version=2", got.Artifacts[0], "Concurrent Title", "v2")
		}
	})

	t.Run("serializes concurrent upserts and book updates under race detector", func(t *testing.T) {
		var files sync.RWMutex
		dir := t.TempDir()
		writeRecordingMetaFile(t, dir, id)
		writeArtifactBookFile(t, dir, id, recordingwire.ArtifactBook{
			Next: 2,
			Rev:  0,
			Artifacts: []recordingwire.StoredArtifact{{
				N:       1,
				ID:      "share:sh1",
				Kind:    recordingwire.ArtifactDoc,
				Source:  recordingwire.ArtifactSourceMagicShare,
				ShareID: "sh1",
				Title:   "Spec",
				Content: "v0",
				Version: 1,
			}},
		})
		core := &artifactForwardedCore{
			dir: dir,
			rec: &Recording{ID: recordingwire.ID(id), Kind: RecordingMeeting, StartedAt: start},
		}
		e := newArtifactForwardedEngine(t, core, &files)

		const upserts, updates = 16, 16
		var wg sync.WaitGroup
		errs := make(chan error, upserts+updates)
		for i := range upserts {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				if _, _, err := e.ArtifactUpsert(id, ArtifactUpsert{
					ID:      "share:sh1",
					Kind:    recordingwire.ArtifactDoc,
					Source:  recordingwire.ArtifactSourceMagicShare,
					ShareID: "sh1",
					Content: fmt.Sprintf("revision %d", idx),
				}); err != nil {
					errs <- err
				}
			}(i)
		}
		for range updates {
			wg.Add(1)
			go func() {
				defer wg.Done()
				files.Lock()
				defer files.Unlock()
				p := filepath.Join(dir, id, artifactsBookName)
				raw, err := os.ReadFile(p)
				if err != nil {
					errs <- err
					return
				}
				var b recordingwire.ArtifactBook
				if err := json.Unmarshal(raw, &b); err != nil {
					errs <- err
					return
				}
				b.Rev++
				out, err := json.Marshal(b)
				if err != nil {
					errs <- err
					return
				}
				if err := os.WriteFile(p, append(out, '\n'), 0o600); err != nil {
					errs <- err
				}
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatalf("concurrent operation: %v", err)
		}

		got := readArtifactBookFile(t, dir, id)
		if want := int64(upserts + updates); got.Rev != want {
			t.Fatalf("final rev = %d, want %d: concurrent book update was lost", got.Rev, want)
		}
	})
}
