package federation

// signInAccent is the light/dark accent pair carried in a mesh record.
type signInAccent struct {
	Light string `json:"light"`
	Dark  string `json:"dark"`
}

// SignInAccent is the exported alias.
type SignInAccent = signInAccent

// signInIdentity is the center's minimal sign-in branding propagated inside the
// mesh Record. The root keeps a type alias so rendering and JSON stay unchanged.
type signInIdentity struct {
	AssistantName string            `json:"assistant_name,omitempty"`
	LookName      string            `json:"look_name,omitempty"`
	LookNames     map[string]string `json:"look_names,omitempty"`
	LookID        string            `json:"look_id"`
	LookRev       string            `json:"look_rev,omitempty"`
	LightSVG      bool              `json:"light_svg,omitempty"`
	DarkSVG       bool              `json:"dark_svg,omitempty"`
	Accent        *signInAccent     `json:"accent,omitempty"`
}

// SignInIdentity is the exported alias.
type SignInIdentity = signInIdentity
