package modelswitch

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"

	"github.com/nwverse/persona/server/internal/proto"
)

// Restore refusal codes of session.restore_model.
const (
	RestoreBusy        = "restore_busy"
	RestoreUnsupported = "restore_unsupported"
	RestoreNothing     = "restore_nothing"
	RestoreUnknown     = "restore_unknown"
	RestoreGone        = "restore_gone"
)

// RestoreReplyScan bounds how much written after a restore is looked through for a reply.
const RestoreReplyScan = 16 << 20

// ReplyAfter reports whether a real reply was written after a mark of markSize
// bytes, advancing *scanned over whole lines it has already looked at. It never
// claims a reply for a file that cannot be read or grew past the scan bound.
func ReplyAfter(path string, markSize int64, scanned *int64) bool {
	st, err := os.Stat(path)
	if err != nil || st.Size() < markSize {
		return true
	}
	if st.Size()-markSize > RestoreReplyScan {
		return true
	}
	if st.Size() == *scanned {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return true
	}
	defer f.Close()
	r := bufio.NewReaderSize(io.NewSectionReader(f, *scanned, st.Size()-*scanned), 64<<10)
	off := *scanned
	for {
		line, err := r.ReadBytes('\n')
		if err != nil { // the last line still being written: looked at again next read
			return false
		}
		off += int64(len(line))
		*scanned = off
		if IsModelReply(line) {
			return true
		}
	}
}

// IsModelReply reports whether line is the main conversation's named-model assistant line.
func IsModelReply(line []byte) bool {
	if !bytes.Contains(line, []byte(`"assistant"`)) {
		return false
	}
	var e struct {
		Type              string `json:"type"`
		IsSidechain       bool   `json:"isSidechain"`
		IsAPIErrorMessage bool   `json:"isApiErrorMessage"`
		Message           *struct {
			Model string `json:"model"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &e) != nil || e.Type != "assistant" || e.IsSidechain || e.IsAPIErrorMessage || e.Message == nil {
		return false
	}
	return e.Message.Model != "" && e.Message.Model != "<synthetic>"
}

// FallbackError classifies a restore snapshot: nil when it runs on a refusal
// fallback, a coded refusal otherwise. bgWait marks a transcript still scanning.
func FallbackError(modelFallback *proto.ModelRefusal, bgWait bool) error {
	if modelFallback == nil && bgWait {
		return Refusal(RestoreUnknown, "这个会话的记录还没读完，Persona 说不准它现在用哪个模型，所以没有关闭任何东西；稍后再试")
	}
	if modelFallback == nil {
		return Refusal(RestoreNothing, "这个会话没有在用拒绝后自动换的模型，不用恢复")
	}
	return nil
}

// ErrRestoreBusy builds the busy restore refusal.
func ErrRestoreBusy() error {
	return Refusal(RestoreBusy, "这个对话正在工作（这一轮、后台任务、压缩或等你回答的卡片还没结束），没有关闭任何东西；结束后再试")
}
