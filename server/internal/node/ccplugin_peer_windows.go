//go:build windows

package node

import (
	"fmt"
	"net"
	"runtime"
	"unsafe"

	"github.com/nwverse/persona/server/internal/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/procinfo"
	"golang.org/x/sys/windows"
)

// ccPluginPeerPID identifies local plugin and hook callers. The Windows
// SIO_AF_UNIX_GETPEERPID syscall lives in agentexec/claude/peer.
func ccPluginPeerPID(c net.Conn) (int, error) { return peer.SocketPeerPID(c) }

// peerRestrictedSIDs reads the peer's primary token, never request metadata or
// process environment. A failed query cannot grant the general node protocol.
func peerRestrictedSIDs(pid int) ([]string, error) {
	p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(p)
	var token windows.Token
	if err := windows.OpenProcessToken(p, windows.TOKEN_QUERY, &token); err != nil {
		return nil, err
	}
	defer token.Close()
	var size uint32
	err = windows.GetTokenInformation(token, windows.TokenRestrictedSids, nil, 0, &size)
	if err != windows.ERROR_INSUFFICIENT_BUFFER || size == 0 || size > 64<<10 {
		return nil, fmt.Errorf("restricted token size: %v", err)
	}
	buf := make([]byte, size)
	if err := windows.GetTokenInformation(token, windows.TokenRestrictedSids, &buf[0], size, &size); err != nil {
		return nil, err
	}
	groups := (*windows.Tokengroups)(unsafe.Pointer(&buf[0]))
	var sids []string
	for _, group := range groups.AllGroups() {
		sids = append(sids, group.Sid.String())
	}
	runtime.KeepAlive(buf)
	return sids, nil
}

func readonlyProcessLineage(pid int) []int {
	parent := hookParentPID()
	if parent == nil {
		return nil
	}
	return lineage(pid, parent)
}

// Use one fresh snapshot for both the peer walk and worker checks. On
// Windows procinfo.Parent is unavailable and a parent PID may be reused.
func hookParentPID() func(int) (int, error) {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer windows.CloseHandle(snapshot)
	parents := map[int]int{}
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err := windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		parents[int(entry.ProcessID)] = int(entry.ParentProcessID)
	}
	return func(child int) (int, error) {
		parent, ok := parents[child]
		if !ok || parent <= 1 {
			return 0, errNoPeer
		}
		childStart, childKnown := procinfo.WindowsStartMarkTime(procStartMarkOf(child))
		parentStart, parentKnown := procinfo.WindowsStartMarkTime(procStartMarkOf(parent))
		// A parent PID reused after the child started is not that child's parent.
		if !childKnown || !parentKnown || parentStart.After(childStart) {
			return 0, errNoPeer
		}
		return parent, nil
	}
}
