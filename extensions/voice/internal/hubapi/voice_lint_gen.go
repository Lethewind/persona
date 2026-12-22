package hubapi

// VoiceLintLang: detected language of the outbound message draft.
// A value this side does not know keeps its raw string and is not Valid.
type VoiceLintLang string

const (
	VoiceLintLangZh VoiceLintLang = "zh"
	VoiceLintLangEn VoiceLintLang = "en"
)

// Valid reports whether v is one of VoiceLintLangs.
func (v VoiceLintLang) Valid() bool {
	switch v {
	case VoiceLintLangZh, VoiceLintLangEn:
		return true
	}
	return false
}

// VoiceLintHardBlockCode: high-severity deterministic fact, polarity, integrity, or commitment guard finding code.
// A value this side does not know keeps its raw string and is not Valid.
type VoiceLintHardBlockCode string

const (
	VoiceLintHardBlockCodeMISSINGURL           VoiceLintHardBlockCode = "MISSING_URL"
	VoiceLintHardBlockCodeMISSINGMENTION       VoiceLintHardBlockCode = "MISSING_MENTION"
	VoiceLintHardBlockCodePOLARITYFLIP         VoiceLintHardBlockCode = "POLARITY_FLIP"
	VoiceLintHardBlockCodeFABRICATEDNEGATION   VoiceLintHardBlockCode = "FABRICATED_NEGATION"
	VoiceLintHardBlockCodeNEWNUMBER            VoiceLintHardBlockCode = "NEW_NUMBER"
	VoiceLintHardBlockCodeENTITYNUMSWAP        VoiceLintHardBlockCode = "ENTITY_NUM_SWAP"
	VoiceLintHardBlockCodeNEWSTATUS            VoiceLintHardBlockCode = "NEW_STATUS"
	VoiceLintHardBlockCodeUNPROMPTEDCOMMITMENT VoiceLintHardBlockCode = "UNPROMPTED_COMMITMENT"
	VoiceLintHardBlockCodeMISSINGTIME          VoiceLintHardBlockCode = "MISSING_TIME"
)

// Valid reports whether v is one of VoiceLintHardBlockCodes.
func (v VoiceLintHardBlockCode) Valid() bool {
	switch v {
	case VoiceLintHardBlockCodeMISSINGURL, VoiceLintHardBlockCodeMISSINGMENTION, VoiceLintHardBlockCodePOLARITYFLIP, VoiceLintHardBlockCodeFABRICATEDNEGATION, VoiceLintHardBlockCodeNEWNUMBER, VoiceLintHardBlockCodeENTITYNUMSWAP, VoiceLintHardBlockCodeNEWSTATUS, VoiceLintHardBlockCodeUNPROMPTEDCOMMITMENT, VoiceLintHardBlockCodeMISSINGTIME:
		return true
	}
	return false
}

// VoiceLintHardBlock: one blocking integrity or fact warning requiring owner review and explicit acknowledgement
// before sending.
type VoiceLintHardBlock struct {
	Code VoiceLintHardBlockCode `json:"code"`
	// Concise human-readable description of the blocking finding.
	Msg string `json:"msg"`
}

// VoiceLintReport: server-computed deterministic voice and fact lint report attached to an outbound approval card or
// reply suggestion.
type VoiceLintReport struct {
	Lang VoiceLintLang `json:"lang"`
	// High-severity fact, polarity, integrity, or commitment alerts rendered prominently at the top of the card.
	HardBlocks []VoiceLintHardBlock `json:"hard_blocks,omitempty"`
}
