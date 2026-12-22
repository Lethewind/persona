package main

import "golang.org/x/text/encoding/simplifiedchinese"

// decodeGBK decodes a GB18030/GBK byte sequence to UTF-8. The passport
// bizExt payload is UTF-8 in current flows; this is a compatibility fallback.
func decodeGBK(b []byte) ([]byte, error) {
	return simplifiedchinese.GBK.NewDecoder().Bytes(b)
}
