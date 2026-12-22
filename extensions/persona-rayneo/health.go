package main

import (
	jsonv2 "encoding/json/v2"
	"fmt"
)

// The relay being reachable only establishes that the phone is online.
// Keep old clients useful without rendering any device-supplied text.
func healthNote(raw []byte) string {
	const unknown = "手机在线，未能确认眼镜状态。"
	var s struct {
		Handoff    *uint8  `json:"notes_handoff"`
		Enabled    *bool   `json:"qa_enabled"`
		Background *bool   `json:"qa_background"`
		Wakes      *uint64 `json:"qa_wakes"`
		Accepted   *uint64 `json:"qa_accepted"`
		Audio      *uint64 `json:"qa_audio"`
		Connected  *bool   `json:"connected"`
		Recording  bool    `json:"recording"`
		Verify     bool    `json:"stop_unconfirmed"`
		Seconds    *uint64 `json:"uptime_s"`
		Replies    *uint64 `json:"status_replies"`
		Retries    *uint64 `json:"retry_total"`
		Rounds     *uint64 `json:"voice_rounds"`
		Received   bool    `json:"audio_received"`
		Decoded    bool    `json:"audio_decoded"`
	}
	if len(raw) > 4096 || jsonv2.Unmarshal(raw, &s) != nil {
		return unknown
	}
	if s.Verify {
		return "手机在线，智记停止尚未确认。请在眼镜上核实。"
	}
	if s.Connected == nil {
		return unknown
	}
	if !*s.Connected {
		return "手机在线，眼镜未连接。"
	}
	var base string
	if s.Handoff != nil && *s.Handoff != 0 {
		if s.Recording {
			return unknown
		}
		switch *s.Handoff {
		case 1:
			base = "智记正在暂停，等待眼镜确认。"
		case 2:
			base = "智记已为问答暂停。"
		case 3:
			base = "智记正在恢复，等待眼镜确认。"
		default:
			return unknown
		}
	} else if s.Recording {
		switch {
		case s.Decoded && s.Received:
			base = "眼镜已连接，手机已成功解码音频。"
		case s.Received:
			base = "眼镜已连接，收到音频，等待解码。"
		case s.Rounds != nil && *s.Rounds > 0:
			base = "眼镜已触发语音，尚未收到音频。"
		case s.Rounds != nil:
			base = "智记已开启，等待语音触发。"
		default:
			base = "眼镜已连接，智记已开启，音频状态未知。"
		}
		if s.Handoff == nil {
			return base
		}
	} else {
		if s.Seconds == nil || s.Replies == nil || s.Retries == nil {
			return "手机在线，眼镜已连接。"
		}
		base = fmt.Sprintf("眼镜已连接 %d 分 %d 秒，累计回执 %d 次，重试 %d 次。", *s.Seconds/60, *s.Seconds%60, *s.Replies, *s.Retries)
	}
	if s.Enabled == nil || s.Background == nil || s.Wakes == nil || s.Accepted == nil || s.Audio == nil {
		return base
	}
	if (!*s.Enabled && *s.Background) || *s.Audio > *s.Accepted {
		return base
	}
	mode := "关闭"
	if *s.Enabled {
		mode = "仅本页"
		if *s.Background {
			mode = "允许后台"
		}
	}
	return base + fmt.Sprintf(" 问答%s。本次连接收到唤醒 %d 次，接听 %d 轮，收到音频 %d 轮。", mode, *s.Wakes, *s.Accepted, *s.Audio)
}
