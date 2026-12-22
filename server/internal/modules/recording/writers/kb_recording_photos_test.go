package writers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/extensions/recording/kbport"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

func TestMinutesModelPhoto(t *testing.T) {
	var p modelPhoto
	for in, want := range map[string]modelPhoto{`3`: 3, `"3"`: 3, `"P3"`: 3, `"[P3]"`: 3, `"p3"`: 3, `0`: 0, `"x"`: 0, `1.5`: 0, `null`: 0} {
		p = 0
		if err := p.UnmarshalJSON([]byte(in)); err != nil || p != want {
			t.Errorf("%s: %d %v", in, p, err)
		}
	}
}

type photoBookTestKBDoc struct {
	kbport.Store
	dir   string
	files *sync.RWMutex
}

func (d *photoBookTestKBDoc) ReadBook(_ context.Context, id kbdoc.DomainID, book kbdoc.BookName) (kbdoc.BookPatch, error) {
	if book != kbdoc.BookPhotos {
		return kbdoc.BookPatch{}, &kbdoc.Error{Code: kbdoc.CodeInvalidParams, Field: "book"}
	}
	d.files.RLock()
	defer d.files.RUnlock()
	raw, err := os.ReadFile(filepath.Join(d.dir, string(id), photosBookName))
	if errors.Is(err, os.ErrNotExist) {
		return kbdoc.BookPatch{}, &kbdoc.Error{Code: kbdoc.CodeNotFound, Field: "book"}
	}
	if err != nil {
		return kbdoc.BookPatch{}, &kbdoc.Error{Code: kbdoc.CodeUnavailable, Message: err.Error()}
	}
	return kbdoc.BookPatch{Book: book, Data: raw}, nil
}

func (d *photoBookTestKBDoc) ReadPart(_ context.Context, _ kbdoc.DomainID, _ kbdoc.DocKind) (kbdoc.DocPart, error) {
	return kbdoc.DocPart{}, &kbdoc.Error{Code: kbdoc.CodeNotFound, Field: "part"}
}

type photoBookTestCore struct {
	recordingwire.Core
	dir       string
	tombstone bool
	readOnly  bool
	rec       *Recording
	onZone    func()
}

func (c *photoBookTestCore) Zone() *time.Location {
	if c.onZone != nil {
		c.onZone()
	}
	return time.UTC
}

func (c *photoBookTestCore) ReadOnly() bool                   { return c.readOnly }
func (c *photoBookTestCore) Tombstoned(recordingwire.ID) bool { return c.tombstone }
func (c *photoBookTestCore) Recording(id recordingwire.ID) (*Recording, bool) {
	if c.tombstone || c.rec == nil || c.rec.ID != id {
		return nil, false
	}
	r := *c.rec
	return &r, true
}
func (c *photoBookTestCore) Path(id recordingwire.ID, f recordingwire.File) string {
	return filepath.Join(c.dir, string(id), string(f))
}
func (c *photoBookTestCore) WriteDurable(path string, data []byte) error {
	return os.WriteFile(path, data, 0o600)
}
func (c *photoBookTestCore) PutPhotoBook(id recordingwire.ID, b *recordingwire.PhotoBook, _ time.Time, _ *time.Location) error {
	raw, err := json.Marshal(b)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(c.dir, string(id), photosBookName), append(raw, '\n'), 0o600)
}
func (c *photoBookTestCore) MeetingChanged(recordingwire.ID, []recordingwire.MeetingPart) {}

func newPhotoBookTestEngine(t *testing.T, core *photoBookTestCore, files *sync.RWMutex) *engine {
	t.Helper()
	var recMu sync.Mutex
	return &engine{
		Store: &store{
			core:       core,
			kb:         &photoBookTestKBDoc{dir: core.dir, files: files},
			recMu:      &recMu,
			recFilesMu: filesLock{Locker: files, read: files.RLocker()},
		},
	}
}

func writePhotoBookFile(t *testing.T, dir, id string, b recordingwire.PhotoBook) {
	t.Helper()
	recDir := filepath.Join(dir, id)
	if err := os.MkdirAll(recDir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(recDir, photosBookName), append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readPhotoBookFile(t *testing.T, dir, id string) recordingwire.PhotoBook {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, id, photosBookName))
	if err != nil {
		t.Fatal(err)
	}
	var got recordingwire.PhotoBook
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestPhotoUpdateLockedSerializesWithConcurrentBookUpdate(t *testing.T) {
	const id = "6e1a4c32-6666-4ddd-8eee-777788889999"
	const photo1ID = "11111111-1111-4111-8111-111111111111"
	const photo2ID = "22222222-2222-4222-8222-222222222222"
	start := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

	t.Run("preserves concurrent book update committed before files lock", func(t *testing.T) {
		var files sync.RWMutex
		dir := t.TempDir()
		writeRecordingMetaFile(t, dir, id)
		writePhotoBookFile(t, dir, id, recordingwire.PhotoBook{
			Next: 2,
			Rev:  1,
			Photos: []recordingwire.StoredPhoto{{
				N:         1,
				ID:        photo1ID,
				Mime:      PhotoJPEG,
				Width:     100,
				Height:    100,
				Forwarded: true,
				Queued:    true,
			}},
		})

		var once sync.Once
		core := &photoBookTestCore{
			dir: dir,
			rec: &Recording{ID: recordingwire.ID(id), Kind: RecordingMeeting, StartedAt: start},
			onZone: func() {
				once.Do(func() {
					// Mirror KBDoc.UpdateBook(BookPhotos): hold files.Lock() and append photo 2.
					files.Lock()
					defer files.Unlock()
					p := filepath.Join(dir, id, photosBookName)
					raw, err := os.ReadFile(p)
					if err != nil {
						t.Errorf("read photos.json: %v", err)
						return
					}
					var b recordingwire.PhotoBook
					if err := json.Unmarshal(raw, &b); err != nil {
						t.Errorf("decode photos.json: %v", err)
						return
					}
					b.Photos = append(b.Photos, recordingwire.StoredPhoto{
						N:      2,
						ID:     photo2ID,
						Mime:   PhotoPNG,
						Width:  200,
						Height: 200,
						Queued: true,
					})
					b.Next = 3
					b.Rev++
					out, err := json.Marshal(b)
					if err != nil {
						t.Errorf("marshal photos.json: %v", err)
						return
					}
					if err := os.WriteFile(p, append(out, '\n'), 0o600); err != nil {
						t.Errorf("write photos.json: %v", err)
					}
				})
			},
		}
		e := newPhotoBookTestEngine(t, core, &files)

		if err := e.PhotoForwarded(id, 1); err != nil {
			t.Fatalf("PhotoForwarded: %v", err)
		}

		got := readPhotoBookFile(t, dir, id)
		if got.Rev != 2 || got.Next != 3 {
			t.Fatalf("book rev/next = (%d, %d), want (2, 3): concurrent book update was overwritten", got.Rev, got.Next)
		}
		if len(got.Photos) != 2 {
			t.Fatalf("photos len = %d, want 2: concurrent photo addition was lost", len(got.Photos))
		}
		if got.Photos[0].N != 1 || got.Photos[0].Queued {
			t.Fatalf("photo 1 = %+v, want N=1 Queued=false", got.Photos[0])
		}
		if got.Photos[1].N != 2 || got.Photos[1].ID != photo2ID {
			t.Fatalf("photo 2 = %+v, want N=2 ID=%s", got.Photos[1], photo2ID)
		}
	})

	t.Run("serializes concurrent PhotoNote and book updates under race detector", func(t *testing.T) {
		var files sync.RWMutex
		dir := t.TempDir()
		writeRecordingMetaFile(t, dir, id)
		writePhotoBookFile(t, dir, id, recordingwire.PhotoBook{
			Next: 2,
			Rev:  0,
			Photos: []recordingwire.StoredPhoto{{
				N:         1,
				ID:        photo1ID,
				Mime:      PhotoJPEG,
				Width:     100,
				Height:    100,
				Forwarded: true,
			}},
		})
		core := &photoBookTestCore{
			dir: dir,
			rec: &Recording{ID: recordingwire.ID(id), Kind: RecordingMeeting, StartedAt: start},
		}
		e := newPhotoBookTestEngine(t, core, &files)

		const notes, updates = 24, 24
		var wg sync.WaitGroup
		errs := make(chan error, notes+updates)
		for i := range notes {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				if err := e.PhotoNote(id, 1, fmt.Sprintf("room note %d", idx)); err != nil {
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
				p := filepath.Join(dir, id, photosBookName)
				raw, err := os.ReadFile(p)
				if err != nil {
					errs <- err
					return
				}
				var b recordingwire.PhotoBook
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

		got := readPhotoBookFile(t, dir, id)
		if want := int64(notes + updates); got.Rev != want {
			t.Fatalf("final rev = %d, want %d: concurrent book update was lost", got.Rev, want)
		}
	})
}

func TestPhotoAddSerializesWithConcurrentBookUpdate(t *testing.T) {
	const id = "7f2b5d43-7777-4eee-9fff-000011112222"
	const photo1ID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	const photo2ID = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	start := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

	t.Run("allocates next number and preserves photo added concurrently before files lock", func(t *testing.T) {
		var files sync.RWMutex
		dir := t.TempDir()
		writeRecordingMetaFile(t, dir, id)

		var once sync.Once
		core := &photoBookTestCore{
			dir: dir,
			rec: &Recording{ID: recordingwire.ID(id), Kind: RecordingMeeting, StartedAt: start},
			onZone: func() {
				once.Do(func() {
					// Simulate KBDoc.UpdateBook(BookPhotos) adding photo 1 concurrently.
					files.Lock()
					defer files.Unlock()
					attDir := filepath.Join(dir, id, photosDir)
					if err := os.MkdirAll(attDir, 0o700); err != nil {
						t.Errorf("mkdir attachments: %v", err)
						return
					}
					if err := os.WriteFile(filepath.Join(attDir, "p1.jpg"), []byte("existing-photo-1"), 0o600); err != nil {
						t.Errorf("write p1.jpg: %v", err)
						return
					}
					b := recordingwire.PhotoBook{
						Next: 2,
						Rev:  1,
						Photos: []recordingwire.StoredPhoto{{
							N:      1,
							ID:     photo1ID,
							Mime:   PhotoJPEG,
							Width:  100,
							Height: 100,
							Digest: "digest-1",
						}},
					}
					out, err := json.Marshal(b)
					if err != nil {
						t.Errorf("marshal photos.json: %v", err)
						return
					}
					if err := os.WriteFile(filepath.Join(dir, id, photosBookName), append(out, '\n'), 0o600); err != nil {
						t.Errorf("write photos.json: %v", err)
					}
				})
			},
		}
		e := newPhotoBookTestEngine(t, core, &files)

		added, created, err := e.PhotoAdd(id, PhotoUpload{
			ID:     photo2ID,
			At:     15,
			Mime:   PhotoJPEG,
			Data:   []byte("new-photo-2"),
			Width:  120,
			Height: 80,
			Digest: "digest-2",
		}, true)
		if err != nil || !created {
			t.Fatalf("PhotoAdd: created=%v err=%v", created, err)
		}
		if added.N != 2 {
			t.Fatalf("added.N = %d, want 2 (collided with concurrently added photo 1)", added.N)
		}

		got := readPhotoBookFile(t, dir, id)
		if got.Rev != 2 || got.Next != 3 || len(got.Photos) != 2 {
			t.Fatalf("book = rev:%d next:%d len:%d, want (2, 3, 2)", got.Rev, got.Next, len(got.Photos))
		}
		if got.Photos[0].ID != photo1ID || got.Photos[1].ID != photo2ID {
			t.Fatalf("photos = %+v, want [%s, %s]", got.Photos, photo1ID, photo2ID)
		}
		img1, err := os.ReadFile(filepath.Join(dir, id, photosDir, "p1.jpg"))
		if err != nil || string(img1) != "existing-photo-1" {
			t.Fatalf("p1.jpg = %q err=%v, want existing-photo-1 intact", string(img1), err)
		}
		img2, err := os.ReadFile(filepath.Join(dir, id, photosDir, "p2.jpg"))
		if err != nil || string(img2) != "new-photo-2" {
			t.Fatalf("p2.jpg = %q err=%v, want new-photo-2", string(img2), err)
		}
	})

	t.Run("deduplicates same photo ID committed concurrently before files lock", func(t *testing.T) {
		var files sync.RWMutex
		dir := t.TempDir()
		writeRecordingMetaFile(t, dir, id)

		var once sync.Once
		core := &photoBookTestCore{
			dir: dir,
			rec: &Recording{ID: recordingwire.ID(id), Kind: RecordingMeeting, StartedAt: start},
			onZone: func() {
				once.Do(func() {
					files.Lock()
					defer files.Unlock()
					b := recordingwire.PhotoBook{
						Next: 2,
						Rev:  1,
						Photos: []recordingwire.StoredPhoto{{
							N:      1,
							ID:     photo1ID,
							Mime:   PhotoJPEG,
							Width:  100,
							Height: 100,
							Digest: "same-digest",
						}},
					}
					out, err := json.Marshal(b)
					if err != nil {
						t.Errorf("marshal photos.json: %v", err)
						return
					}
					if err := os.WriteFile(filepath.Join(dir, id, photosBookName), append(out, '\n'), 0o600); err != nil {
						t.Errorf("write photos.json: %v", err)
					}
				})
			},
		}
		e := newPhotoBookTestEngine(t, core, &files)

		gotPhoto, created, err := e.PhotoAdd(id, PhotoUpload{
			ID:     photo1ID,
			At:     10,
			Mime:   PhotoJPEG,
			Data:   []byte("same-image"),
			Width:  100,
			Height: 100,
			Digest: "same-digest",
		}, true)
		if err != nil {
			t.Fatalf("PhotoAdd duplicate retry: %v", err)
		}
		if created || gotPhoto.N != 1 {
			t.Fatalf("PhotoAdd duplicate retry = (N=%d created=%v), want (1, false)", gotPhoto.N, created)
		}
		got := readPhotoBookFile(t, dir, id)
		if got.Rev != 1 || len(got.Photos) != 1 {
			t.Fatalf("book = rev:%d len:%d, want (1, 1)", got.Rev, len(got.Photos))
		}
	})
}
