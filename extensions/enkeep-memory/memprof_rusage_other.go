//go:build !unix

package main

func readProcessOSMemory() (rssBytes, maxRSSBytes int64) {
	return 0, 0
}
