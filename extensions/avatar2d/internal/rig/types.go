// Package rig loads rig2d-pack v1 and renders animated frames.
package rig

import "image"

type Doc = map[string]any

// Spec is normalized as JSON: numbers are float64, arrays are []any,
// eyes are always an array, variant eye overrides use decimal index keys.
type Pack struct {
	Dir, ID, Label, SHA256 string
	W, H                   int
	Spec                   Doc
	Images                 map[string]*image.NRGBA
	Poster                 [4]int
}

func (p *Pack) Variants() []Doc {
	var out []Doc
	for _, v := range p.Spec["variants"].([]any) {
		a := v.(Doc)
		out = append(out, Doc{"id": a["id"], "label": a["label"]})
	}
	return out
}
func (p *Pack) VariantIndex(id string) int {
	for i, v := range p.Variants() {
		if v["id"] == id {
			return i
		}
	}
	return -1
}

type State struct {
	Eyes         float64            `json:"eyes"`
	EyeOpenState string             `json:"eye_open_state"`
	Gaze         [2]float64         `json:"gaze"`
	Mouth        string             `json:"mouth"`
	Brows        string             `json:"brows"`
	Overlays     map[string]float64 `json:"overlays"`
	Deform       map[string]float64 `json:"deform"`
	HeadRoll     float64            `json:"head_roll"`
	HeadPitch    float64            `json:"head_pitch"`
	HeadYaw      float64            `json:"head_yaw"`
	HeadLift     float64            `json:"head_lift"`
	Shift        [2]float64         `json:"shift"`
	Breath       float64            `json:"breath"`
	HairLag      [2]float64         `json:"hair_lag"`
	Variant      int                `json:"variant"`
	VariantTo    int                `json:"variant_to"`
	VariantMix   float64            `json:"variant_mix"`
}

func Rest(variant int) State {
	return State{EyeOpenState: "open", Mouth: "X", Variant: variant, VariantTo: -1}
}
