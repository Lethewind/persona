package main

// fileEntry is the model-facing listing row.
type fileEntry struct {
	Name     string `json:"name"`
	IsDir    bool   `json:"is_dir"`
	Size     int64  `json:"size_bytes,omitempty"`
	SizeText string `json:"size_text,omitempty"`
	Modified string `json:"modified,omitempty"`
	FileID   string `json:"file_id,omitempty"`
}

// shareRecord is the model-facing share row. The code is returned only in the
// local tool result and is never written to the audit log.
type shareRecord struct {
	Index      int    `json:"index"`
	ShareID    string `json:"share_id,omitempty"`
	URL        string `json:"url,omitempty"`
	Name       string `json:"name,omitempty"`
	Expiration string `json:"expiration,omitempty"`
	Status     string `json:"status,omitempty"`
	Code       string `json:"code,omitempty"`
}
