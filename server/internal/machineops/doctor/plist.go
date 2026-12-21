package doctor

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
)

// errBinaryPlist marks a binary property list, which the doctor only inspects
// for ProcessType in XML plists.
var errBinaryPlist = errors.New("binary property list")

// plistEntry is one key of an XML property list's top-level dictionary: the
// element of its value ("string", "true", "dict"...), the text of a simple
// value, and where the value is in the file.
type plistEntry struct {
	elem, text string
	start, end int64
}

// plistTop reads an XML property list's top-level dictionary, and where it
// closes (the offset of its </dict>).
func plistTop(b []byte) (map[string]plistEntry, int64, error) {
	if bytes.HasPrefix(b, []byte("bplist")) {
		return nil, 0, errBinaryPlist
	}
	d := xml.NewDecoder(bytes.NewReader(b))
	for _, name := range []string{"plist", "dict"} {
		if err := plistEnter(d, name); err != nil {
			return nil, 0, err
		}
	}
	entries := map[string]plistEntry{}
	key, haveKey := "", false
	for {
		at := d.InputOffset()
		tok, err := d.Token()
		if err != nil {
			return nil, 0, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "key" {
				if err := d.DecodeElement(&key, &t); err != nil {
					return nil, 0, err
				}
				haveKey = true
				continue
			}
			if !haveKey {
				return nil, 0, fmt.Errorf("<%s> without a key", t.Name.Local)
			}
			e := plistEntry{elem: t.Name.Local, start: at}
			switch t.Name.Local {
			case "dict", "array":
				err = d.Skip()
			default:
				err = d.DecodeElement(&e.text, &t)
			}
			if err != nil {
				return nil, 0, err
			}
			e.end = d.InputOffset()
			entries[key] = e
			key, haveKey = "", false
		case xml.EndElement:
			if t.Name.Local != "dict" || at == d.InputOffset() { // <dict/> closes where it opens: no room for a key
				return nil, 0, errors.New("empty top-level dictionary")
			}
			return entries, at, nil
		}
	}
}

// plistEnter reads up to and including the start of element name.
func plistEnter(d *xml.Decoder, name string) error {
	for {
		tok, err := d.Token()
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local != name {
				return fmt.Errorf("<%s> where <%s> should be", t.Name.Local, name)
			}
			return nil
		case xml.EndElement:
			return fmt.Errorf("</%s> where <%s> should be", t.Name.Local, name)
		}
	}
}
