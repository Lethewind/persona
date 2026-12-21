package federation

import "encoding/json"

// MachineCfgDecoder turns one peer record's raw "cfg" object into the root's
// concrete machine-config value. federation cannot import the root hub package
// (the root imports federation), so the root wires the generic instantiation
// DecodeMachineCfg[hub.MachineConfig] when it builds the Peer.
type MachineCfgDecoder func(json.RawMessage) (any, error)

// DecodeMachineCfg decodes a machine cfg through the root's concrete config
// type. Decoding through that type preserves the pre-extraction typed decode
// semantics: fields the local config does not declare are dropped, and the
// non-omitempty id/name/kind fields normalize to zero values when a member
// omitted them. An empty payload (a record without cfg) yields the zero value,
// matching json.Unmarshal into the struct.
func DecodeMachineCfg[T any](raw json.RawMessage) (any, error) {
	var cfg T
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return nil, err
		}
	}
	return cfg, nil
}

// UnmarshalJSON keeps a machine's cfg as the raw JSON object until the peer
// decodes it through the root's concrete config type. Without this, decoding
// into the opaque Cfg any field would retain a remote cfg as map[string]any.
func (m *recMachine) UnmarshalJSON(data []byte) error {
	type plain recMachine // strip this method so the alias decode does not recurse
	var aux struct {
		plain
		Cfg json.RawMessage `json:"cfg"` // shadows the embedded Cfg any
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	*m = recMachine(aux.plain)
	m.Cfg = aux.Cfg
	return nil
}

// DecodeRecord decodes a peer-published record and normalizes every machine cfg
// through decodeCfg before the record enters the mesh. A cfg the concrete type
// cannot decode rejects the whole record, matching the old json.Unmarshal into
// hubRecord failing and receivePeerRecord dropping it.
func DecodeRecord(raw json.RawMessage, decodeCfg MachineCfgDecoder) (*Record, error) {
	var rec Record
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, err
	}
	if decodeCfg == nil {
		return &rec, nil
	}
	for i := range rec.Machines {
		rawCfg, _ := rec.Machines[i].Cfg.(json.RawMessage)
		cfg, err := decodeCfg(rawCfg)
		if err != nil {
			return nil, err
		}
		rec.Machines[i].Cfg = cfg
	}
	return &rec, nil
}
