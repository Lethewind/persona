// Package codec binds the Cisco-provided OpenH264 2.7.0 encoder on LP64.
package codec

import (
	"errors"
	"fmt"
	"runtime"
	"unsafe"

	"github.com/ebitengine/purego"
)

// Layouts from codec/api/wels/codec_app_def.h at v2.7.0. Preserve the
// defaults from GetDefaultParams for options not explicitly overridden.
type spatial struct {
	Width, Height          int32
	FPS                    float32
	Rate, MaxRate, Profile int32
	_                      [176]byte
}
type params struct {
	Usage, Width, Height, Rate, RateControl    int32
	FPS                                        float32
	Temporal, Spatial                          int32
	Layers                                     [4]spatial
	Complexity, Period, References, Strategy   int32
	_                                          [8]byte
	Entropy                                    int32
	Skip                                       bool
	_                                          [31]byte
	Threads                                    uint16
	_                                          [14]byte
	Denoise, Background, Adaptive, Crop, Scene bool
	_                                          [11]byte
}
type picture struct {
	Format        int32
	Stride        [4]int32
	Data          [4]*byte
	Width, Height int32
	Time          int64
	PSNR          [3]bool
}
type layer struct {
	_       [16]byte
	Count   int32
	Lengths *int32
	Buffer  *byte
	PSNR    [3]float32
}
type info struct {
	Count      int32
	Layers     [128]layer
	Type, Size int32
	Time       int64
}

// The C interface in codec_api.h represents ISVCEncoder as a vtable.
type instance struct{ V *[9]uintptr }
type Library struct {
	create  func(**instance) int32
	destroy func(*instance)
}

func open(path string) (*Library, error) {
	h, err := purego.Dlopen(path, purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return nil, fmt.Errorf("cannot load OpenH264 (check the system C++ runtime): %w", err)
	}
	l := new(Library)
	for name, dst := range map[string]any{"WelsCreateSVCEncoder": &l.create, "WelsDestroySVCEncoder": &l.destroy} {
		addr, err := purego.Dlsym(h, name)
		if err != nil {
			purego.Dlclose(h)
			return nil, err
		}
		purego.RegisterFunc(dst, addr)
	}
	return l, nil
}

// Encoder is owned by a single session's media loop.
type Encoder struct {
	lib    *Library
	self   *instance
	encode func(*instance, *picture, *info) int32
	force  func(*instance, bool, int32) int32
	stop   func(*instance) int32
	pic    picture
	bs     info
	bytes  []byte
}

func (l *Library) New(w, h, fps int) (*Encoder, error) {
	if w < 16 || h < 16 || w > 4096 || h > 4096 || w%2 != 0 || h%2 != 0 || fps != 25 {
		return nil, errors.New("unsupported OpenH264 video dimensions or frame rate")
	}
	e := &Encoder{lib: l}
	if rc := l.create(&e.self); rc != 0 || e.self == nil {
		return nil, fmt.Errorf("OpenH264 create failed (%d)", rc)
	}
	var defaults, init func(*instance, *params) int32
	v := e.self.V
	purego.RegisterFunc(&init, v[1])
	purego.RegisterFunc(&defaults, v[2])
	purego.RegisterFunc(&e.stop, v[3])
	purego.RegisterFunc(&e.encode, v[4])
	purego.RegisterFunc(&e.force, v[6])
	p := new(params)
	if rc := defaults(e.self, p); rc != 0 {
		l.destroy(e.self)
		return nil, fmt.Errorf("OpenH264 defaults failed (%d)", rc)
	}
	p.Usage, p.Complexity, p.Threads = 0, 0, 1 // camera realtime, low complexity
	p.Width, p.Height, p.FPS = int32(w), int32(h), float32(fps)
	p.Temporal, p.Spatial, p.References, p.Period = 1, 1, 1, int32(2*fps)
	// Disabling frame skipping preserves the RTP clock. This makes the rate
	// a target rather than a hard ceiling.
	p.Rate, p.RateControl, p.Skip = 1200000, 1, false
	p.Entropy, p.Denoise, p.Scene = 0, false, false
	a := &p.Layers[0]
	a.Width, a.Height, a.FPS, a.Rate, a.Profile = p.Width, p.Height, p.FPS, p.Rate, 66 // baseline, CAVLC
	if rc := init(e.self, p); rc != 0 {
		l.destroy(e.self)
		return nil, fmt.Errorf("OpenH264 initialize failed (%d)", rc)
	}
	e.pic = picture{Width: p.Width, Height: p.Height, Format: 23, Stride: [4]int32{p.Width, p.Width / 2, p.Width / 2}}
	return e, nil
}
func (e *Encoder) Close() {
	if e.self != nil {
		e.stop(e.self)
		e.lib.destroy(e.self)
		e.self = nil
	}
}
func (e *Encoder) ForceKeyFrame() error {
	if rc := e.force(e.self, true, -1); rc != 0 {
		return fmt.Errorf("OpenH264 IDR failed (%d)", rc)
	}
	return nil
}

// Encode returns one Annex B access unit, valid until the next call.
func (e *Encoder) Encode(yuv []byte) ([]byte, error) {
	n := int(e.pic.Width * e.pic.Height)
	if len(yuv) != n*3/2 {
		return nil, errors.New("invalid I420 frame length")
	}
	e.pic.Data = [4]*byte{&yuv[0], &yuv[n], &yuv[n+n/4]}
	rc := e.encode(e.self, &e.pic, &e.bs)
	runtime.KeepAlive(yuv)
	e.pic.Data = [4]*byte{}
	e.pic.Time += 40
	if rc != 0 || e.bs.Count < 1 || int(e.bs.Count) > len(e.bs.Layers) || e.bs.Size <= 0 || e.bs.Size > 32<<20 {
		return nil, fmt.Errorf("OpenH264 encode failed (%d, type %d)", rc, e.bs.Type)
	}
	e.bytes = e.bytes[:0]
	for i := range e.bs.Count {
		l := &e.bs.Layers[i]
		if l.Count < 1 || l.Count > 4096 || l.Lengths == nil || l.Buffer == nil {
			return nil, errors.New("invalid OpenH264 layer")
		}
		size := 0
		for _, k := range unsafe.Slice(l.Lengths, l.Count) {
			if k <= 0 || int(k)+size > int(e.bs.Size)-len(e.bytes) {
				return nil, errors.New("invalid OpenH264 NAL size")
			}
			size += int(k)
		}
		e.bytes = append(e.bytes, unsafe.Slice(l.Buffer, size)...)
	}
	if len(e.bytes) != int(e.bs.Size) {
		return nil, errors.New("incomplete OpenH264 access unit")
	}
	return e.bytes, nil
}
