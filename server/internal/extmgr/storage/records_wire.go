package storage

import (
	"encoding/base64"
	"strconv"
	"strings"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
)

// RecordScanQuery converts a wire scan request to the engine query.
func RecordScanQuery(in wire.RecordsScanParams) (extension.RecordScanQuery, error) {
	query := extension.RecordScanQuery{
		Collection: extension.RecordCollection(in.Collection), Order: extension.RecordScanOrder(in.Order),
		Cursor: in.Cursor, Limit: in.Limit,
	}
	var err error
	if in.LowerB64 != "" {
		if query.Lower, err = DecodeRecordWireBytes(in.LowerB64, extension.RecordSortKeyBytes); err != nil {
			return query, err
		}
	}
	if in.UpperB64 != "" {
		if query.Upper, err = DecodeRecordWireBytes(in.UpperB64, extension.RecordSortKeyBytes); err != nil {
			return query, err
		}
	}
	if in.AfterSeq != "" {
		if query.AfterSeq, err = ParseRecordWireSequence(in.AfterSeq); err != nil {
			return query, err
		}
	}
	return query, nil
}

// ParseRecordWireSequence parses a positive sequence the wire encodes as a canonical decimal string.
func ParseRecordWireSequence(text string) (extension.RecordSequence, error) {
	if text == "" || text != "0" && strings.HasPrefix(text, "0") {
		return 0, extension.ErrRecordInvalid
	}
	value, err := strconv.ParseInt(text, 10, 64)
	if err != nil || value < 0 || strconv.FormatInt(value, 10) != text {
		return 0, extension.ErrRecordInvalid
	}
	return extension.RecordSequence(value), nil
}

// DecodeRecordWireBytes decodes a canonical base64 field bounded by limit.
func DecodeRecordWireBytes(text string, limit int) ([]byte, error) {
	data, err := decodeData(text, limit)
	if err != nil {
		return nil, extension.ErrRecordInvalid
	}
	return data, nil
}

// RecordWire converts one stored record to its wire shape.
func RecordWire(item extension.StorageRecord) wire.StorageRecord {
	return wire.StorageRecord{
		Key: string(item.Key), Revision: strconv.FormatInt(int64(item.Revision), 10),
		Seq:        strconv.FormatInt(int64(item.Seq), 10),
		SortKeyB64: base64.StdEncoding.EncodeToString(item.SortKey),
		DataB64:    base64.StdEncoding.EncodeToString(item.Data),
	}
}

// RecordGetWire converts a get result to the wire shape.
func RecordGetWire(value extension.RecordGetResult) wire.RecordsGetResult {
	out := wire.RecordsGetResult{HighSeq: strconv.FormatInt(int64(value.HighSeq), 10), Consumed: value.Consumed}
	out.Results = make([]wire.RecordLookup, 0, len(value.Results))
	for _, lookup := range value.Results {
		item := wire.RecordLookup{Key: string(lookup.Key), Found: lookup.Found}
		if lookup.Record != nil {
			record := RecordWire(*lookup.Record)
			item.Record = &record
		}
		out.Results = append(out.Results, item)
	}
	return out
}

// RecordScanWire converts a scan result to the wire shape.
func RecordScanWire(value extension.RecordScanResult) wire.RecordsScanResult {
	out := wire.RecordsScanResult{
		HighSeq: strconv.FormatInt(int64(value.HighSeq), 10), NextCursor: value.NextCursor, HasMore: value.HasMore,
		Records: make([]wire.StorageRecord, 0, len(value.Records)),
	}
	for _, item := range value.Records {
		out.Records = append(out.Records, RecordWire(item))
	}
	return out
}

// RecordCommitWire converts a commit result to the wire shape.
func RecordCommitWire(value extension.RecordCommitResult) wire.RecordsCommitResult {
	out := wire.RecordsCommitResult{RequestID: wire.RecordsRequestID(value.RequestID), State: wire.RecordsCommitState(value.State), NextPart: value.NextPart}
	for _, head := range value.Heads {
		item := wire.RecordCommitHead{
			Collection: string(head.Collection), HighSeq: strconv.FormatInt(int64(head.HighSeq), 10), Changed: head.Changed,
		}
		if head.FirstSeq > 0 {
			item.FirstSeq = strconv.FormatInt(int64(head.FirstSeq), 10)
		}
		out.Heads = append(out.Heads, item)
	}
	return out
}
