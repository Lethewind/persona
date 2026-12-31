package proto

const CodeNodeUpdateBusy = "node_update_busy"

const (
	DefaultNodeUpdateHandoffGraceSeconds = 60
	MaxNodeUpdateHandoffGraceSeconds     = 86400
)

const (
	NodeUpdateEncodingGzip = "gzip"
)

// NodeUpdateBeginParams describes a node executable update transaction.
// Size and SHA256 always describe the uncompressed executable, never an archive.
// When Encoding is "gzip" (negotiated via node_update_gzip_v1), chunks carry the
// gzip-compressed stream described by CompressedSize and CompressedSHA256.
type NodeUpdateBeginParams struct {
	Size             int64  `json:"size"`
	SHA256           string `json:"sha256"`
	Version          string `json:"version"`
	Encoding         string `json:"encoding,omitempty"`
	CompressedSize   int64  `json:"compressed_size,omitempty"`
	CompressedSHA256 string `json:"compressed_sha256,omitempty"`
}
type NodeUpdateBeginResult struct {
	ID     string `json:"id"`
	Offset int64  `json:"offset"`
}

// NodeUpdatePullParams instructs a node advertising node_update_pull_v1 to download
// a gzipped release artifact directly from public HTTPS URLs and stage it into a normal
// nodeupdate transaction ready for node.update.commit.
// Size and SHA256 verify the compressed archive; BinarySHA256 verifies the unpacked binary.
type NodeUpdatePullParams struct {
	Version      string   `json:"version"`
	URLs         []string `json:"urls"`
	Size         int64    `json:"size"`
	SHA256       string   `json:"sha256"`
	BinarySHA256 string   `json:"binary_sha256"`
}

// NodeUpdatePullResult returns the staged transaction ID and verified unpacked byte count.
type NodeUpdatePullResult struct {
	ID     NodeUpdateID `json:"id"`
	Offset int64        `json:"offset"`
}
type NodeUpdateChunkParams struct {
	ID     string `json:"id"`
	Offset int64  `json:"offset"`
	Data   []byte `json:"data"`
}
type NodeUpdateChunkResult struct {
	Offset int64 `json:"offset"`
}
type NodeUpdateCommitParams struct {
	ID                  string `json:"id"`
	HandoffGraceSeconds *int   `json:"handoff_grace_seconds,omitempty"`
}
type NodeUpdateCommitResult struct {
	Accepted bool   `json:"accepted"`
	ID       string `json:"id"`
}
type NodeUpdateAbortParams struct {
	ID string `json:"id"`
}
type NodeUpdateConfirmParams struct {
	Version string `json:"version"`
}

// NodeUpdatePreflightFailure identifies the committed update whose replacement could not be started.
type NodeUpdatePreflightFailure struct {
	ID    string `json:"id"`
	Error string `json:"error"`
}

// NodeUpdateID identifies a node update transaction.
type NodeUpdateID string

// NodeUpdateDraining identifies a committed update waiting for active work to drain before handover.
type NodeUpdateDraining struct {
	ID     NodeUpdateID `json:"id"`
	Target string       `json:"target,omitempty"`
}

// NodeUpdateTriggerBundleParams asks a bundle-managed macOS node to trigger an app-bundle update check.
type NodeUpdateTriggerBundleParams struct {
	Channel string `json:"channel,omitempty"`
}

// NodeUpdateTriggerBundleResult reports whether the bundle update check was triggered.
type NodeUpdateTriggerBundleResult struct {
	Triggered bool   `json:"triggered"`
	Reason    string `json:"reason,omitempty"`
}
