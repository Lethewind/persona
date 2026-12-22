// Package ark is the Volcengine Ark Seedance video generation task client: create a task, read it, list tasks, poll a
// task to its end, and check an API key. It targets the public Ark API and carries no storage or UI: the caller owns
// the key, the requests and the history.
//
// Every parameter is checked before a request is sent (closed sets for the models, resolutions, ratios, frame rate,
// duration by model and the seed) and an answer is checked before it is used (a closed set of task states, an https
// video URL). Errors never carry the API key or a signed URL's query: the client redacts both before a message leaves
// it.
package ark

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// DefaultBaseURL is the public Ark API the client targets unless a stand-in is configured.
const DefaultBaseURL = "https://ark.cn-beijing.volces.com"

// Models are the Seedance model ids the catalog verified, the default first. An id outside this list is refused
// before a request is sent: the service would bill for anything it knows.
var Models = []string{
	"doubao-seedance-2-5-260628",
	"doubao-seedance-2-5-flash-261115",
	"doubao-seedance-2-0-mini-260615",
	"doubao-seedance-2-0-fast-260128",
	"doubao-seedance-2-0-260128",
	"doubao-seedance-1-0-pro-fast-251015",
}

// DefaultModel is the model a request uses when it names none.
const DefaultModel = "doubao-seedance-2-5-260628"

// Ratios and FPS are the closed sets a request may name; a model's resolutions are in its Spec. FPS is the output
// frame rate, which Seedance keeps at 24; another rate is refused rather than silently ignored.
var (
	Ratios = []string{"16:9", "9:16", "1:1", "4:3", "3:4", "21:9", "adaptive"}
	FPS    = []int{24}
)

// DefaultResolution, DefaultRatio and DefaultDuration are the values a request uses when it names none.
const (
	DefaultResolution = "720p"
	DefaultRatio      = "16:9"
	DefaultDuration   = 5
)

// seedMost bounds a seed: the service takes a signed 32-bit integer.
const seedMost = 2147483647

// Spec is what one model accepts: the duration range in whole seconds, its resolutions, and whether it generates
// audio.
type Spec struct {
	MinDuration int
	MaxDuration int
	Resolutions []string
	Audio       bool
}

// Specs are the models by id. The 2.5 family takes 4–30 s, 2.0 takes 4–15 s, and 1.0 takes 2–12 s; the flash 2.5
// model stops at 720p, as do the 2.0 models. Only 2.x generates audio.
var Specs = map[string]Spec{
	"doubao-seedance-2-5-260628":       {MinDuration: 4, MaxDuration: 30, Resolutions: []string{"480p", "720p", "1080p"}, Audio: true},
	"doubao-seedance-2-5-flash-261115": {MinDuration: 4, MaxDuration: 30, Resolutions: []string{"480p", "720p"}, Audio: true},
	"doubao-seedance-2-0-mini-260615":  {MinDuration: 4, MaxDuration: 15, Resolutions: []string{"480p", "720p"}, Audio: true},
	"doubao-seedance-2-0-fast-260128":  {MinDuration: 4, MaxDuration: 15, Resolutions: []string{"480p", "720p"}, Audio: true},
	"doubao-seedance-2-0-260128":       {MinDuration: 4, MaxDuration: 15, Resolutions: []string{"480p", "720p"}, Audio: true},
	"doubao-seedance-1-0-pro-fast-251015": {
		MinDuration: 2, MaxDuration: 12, Resolutions: []string{"480p", "720p", "1080p"},
	},
}

// Params is one validated video generation request.
type Params struct {
	Model         string
	Prompt        string
	Resolution    string
	Ratio         string
	Duration      int
	FPS           int
	GenerateAudio *bool // nil: the service's default (true where the model generates audio)
	Seed          *int64
}

// ValidationError is a parameter the request cannot carry: the field, a stable code for the caller's own wording,
// and an English message for logs and tests.
type ValidationError struct {
	Field   string
	Code    string
	Message string
	// Args fill the caller's own text for Code.
	Args map[string]any
}

func (e *ValidationError) Error() string { return e.Message }

func invalid(field, code, format string, args ...any) *ValidationError {
	return &ValidationError{Field: field, Code: code, Message: fmt.Sprintf(format, args...)}
}

// withArgs adds the values the caller's text fills for the error's code.
func withArgs(v *ValidationError, args map[string]any) *ValidationError {
	v.Args = args
	return v
}

// fillDefaults sets the values that may be left out (an empty model, resolution or ratio means "the default"); a
// duration and a frame rate are always named, so an explicit zero is checked, not defaulted.
func (p *Params) fillDefaults() {
	if p.Model == "" {
		p.Model = DefaultModel
	}
	if p.Resolution == "" {
		p.Resolution = DefaultResolution
	}
	if p.Ratio == "" {
		p.Ratio = DefaultRatio
	}
}

// Validate fills the defaults and checks the request. It fails closed: an unknown model, resolution, ratio, frame
// rate, a duration outside the model's range, a seed out of range, or audio on a model that has none is refused.
func (p *Params) Validate() error {
	p.fillDefaults()
	p.Prompt = strings.TrimSpace(p.Prompt)
	if p.Prompt == "" {
		return invalid("prompt", "prompt_empty", "the prompt is empty")
	}
	if n := len([]rune(p.Prompt)); n > 2000 {
		return withArgs(invalid("prompt", "prompt_too_long", "the prompt is %d characters; at most 2000", n),
			map[string]any{"count": n})
	}
	if err := validateModel(p.Model, p.Resolution, p.Ratio, p.Duration, p.GenerateAudio); err != nil {
		return err
	}
	if !slices.Contains(FPS, p.FPS) {
		return withArgs(invalid("fps", "bad_fps", "Seedance writes 24 fps, not %d", p.FPS), map[string]any{"fps": p.FPS})
	}
	if p.Seed != nil && (*p.Seed < 0 || *p.Seed > seedMost) {
		return withArgs(invalid("seed", "bad_seed", "the seed is 0 to %d, not %d", seedMost, *p.Seed),
			map[string]any{"max": seedMost, "seed": *p.Seed})
	}
	return nil
}

// ValidateSettings checks the values a saved configuration carries, with the same closed sets and ranges as a
// request (the prompt and frame rate a request adds are not part of it).
func ValidateSettings(model, resolution, ratio string, duration int, audio *bool) error {
	if model == "" {
		model = DefaultModel
	}
	if resolution == "" {
		resolution = DefaultResolution
	}
	if ratio == "" {
		ratio = DefaultRatio
	}
	return validateModel(model, resolution, ratio, duration, audio)
}

// validateModel checks the model and the values it constrains.
func validateModel(model, resolution, ratio string, duration int, audio *bool) error {
	spec, ok := Specs[model]
	if !ok || !slices.Contains(Models, model) {
		return withArgs(invalid("model", "unknown_model", "unknown model %q", model), map[string]any{"model": model})
	}
	if !slices.Contains(spec.Resolutions, resolution) {
		return withArgs(invalid("resolution", "bad_resolution", "model %s makes %s, not %q", model, strings.Join(spec.Resolutions, ", "), resolution),
			map[string]any{"model": model, "resolution": resolution, "allowed": strings.Join(spec.Resolutions, ", ")})
	}
	if !slices.Contains(Ratios, ratio) {
		return withArgs(invalid("ratio", "bad_ratio", "%q is not one of %s", ratio, strings.Join(Ratios, ", ")),
			map[string]any{"ratio": ratio, "allowed": strings.Join(Ratios, ", ")})
	}
	if duration < spec.MinDuration || duration > spec.MaxDuration {
		return withArgs(invalid("duration", "bad_duration", "model %s makes %d–%d s videos, not %d s", model, spec.MinDuration, spec.MaxDuration, duration),
			map[string]any{"model": model, "min": spec.MinDuration, "max": spec.MaxDuration, "duration": duration})
	}
	if audio != nil && *audio && !spec.Audio {
		return withArgs(invalid("generate_audio", "no_audio", "model %s does not generate audio", model), map[string]any{"model": model})
	}
	return nil
}

// AsValidation returns the ValidationError err is, if it is one.
func AsValidation(err error) (*ValidationError, bool) {
	var v *ValidationError
	if errors.As(err, &v) {
		return v, true
	}
	return nil, false
}
