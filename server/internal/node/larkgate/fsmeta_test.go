package larkgate

import (
	"io/fs"
	"time"
)

// badSysInfo is an os.FileInfo whose Sys value is not the platform stat type,
// so platform FileInfoSys implementations must take the failed-assertion path
// and report OK false instead of fabricating owner metadata.
type badSysInfo struct{}

func (badSysInfo) Name() string       { return "bad" }
func (badSysInfo) Size() int64        { return 0 }
func (badSysInfo) Mode() fs.FileMode  { return 0o600 }
func (badSysInfo) ModTime() time.Time { return time.Time{} }
func (badSysInfo) IsDir() bool        { return false }
func (badSysInfo) Sys() any           { return "not-a-stat" }
