//go:build !linux && !darwin

package larkgate

import "os"

func FileInfoSys(info os.FileInfo, _ string) FileOwner { return FileOwner{} }
