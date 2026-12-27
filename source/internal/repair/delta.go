package repair

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
)

const magic = "PS1\x00"

// The stream stores both DLL lengths and successive splices. Each splice has
// three little-endian uint32 fields for bytes to copy, remove and insert,
// followed by the removed and inserted bytes. The last unchanged suffix is
// implicit. Reverse application exchanges the removed and inserted bytes.
type splice struct {
	keep int
	old  []byte
	new  []byte
}

type delta struct {
	beforeLen int
	afterLen  int
	changes   []splice
}

func encodeDelta(before, after []byte) (string, error) {
	prefix := 0
	for prefix < len(before) && prefix < len(after) && before[prefix] == after[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(before)-prefix && suffix < len(after)-prefix &&
		before[len(before)-1-suffix] == after[len(after)-1-suffix] {
		suffix++
	}
	oldMiddle := before[prefix : len(before)-suffix]
	newMiddle := after[prefix : len(after)-suffix]
	result := []byte(magic)
	result = binary.LittleEndian.AppendUint32(result, uint32(len(before)))
	result = binary.LittleEndian.AppendUint32(result, uint32(len(after)))
	appendSplice := func(keep int, old, next []byte) error {
		if base64.StdEncoding.EncodedLen(len(result)+12+len(old)+len(next)) > MaxData {
			return errors.New("DLL changes exceed the repair delta size limit")
		}
		for _, n := range []int{keep, len(old), len(next)} {
			result = binary.LittleEndian.AppendUint32(result, uint32(n))
		}
		result = append(result, old...)
		result = append(result, next...)
		return nil
	}
	if len(oldMiddle) != len(newMiddle) {
		if err := appendSplice(prefix, oldMiddle, newMiddle); err != nil {
			return "", err
		}
	} else {
		// Matching runs within a same-length edit avoid copying sparse edits
		// across an otherwise large DLL into the repair.
		start, keep := 0, prefix
		for pos := 0; pos < len(oldMiddle); {
			if oldMiddle[pos] != newMiddle[pos] {
				pos++
				continue
			}
			end := pos + 1
			for end < len(oldMiddle) && oldMiddle[end] == newMiddle[end] {
				end++
			}
			if end-pos >= 16 {
				if err := appendSplice(keep, oldMiddle[start:pos], newMiddle[start:pos]); err != nil {
					return "", err
				}
				start, keep = end, end-pos
			}
			pos = end
		}
		if start < len(oldMiddle) {
			if err := appendSplice(keep, oldMiddle[start:], newMiddle[start:]); err != nil {
				return "", err
			}
		}
	}
	return base64.StdEncoding.EncodeToString(result), nil
}

func decodeDelta(encoded string) (delta, error) {
	invalid := errors.New("invalid binary repair delta")
	if len(encoded) > MaxData {
		return delta{}, invalid
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || len(raw) < 24 || string(raw[:4]) != magic {
		return delta{}, invalid
	}
	read := func(raw []byte) int { return int(binary.LittleEndian.Uint32(raw)) }
	d := delta{beforeLen: read(raw[4:]), afterLen: read(raw[8:])}
	if d.beforeLen <= 0 || d.beforeLen > MaxDLL || d.afterLen <= 0 || d.afterLen > MaxDLL {
		return delta{}, invalid
	}
	oldLeft, newLeft := d.beforeLen, d.afterLen
	for raw = raw[12:]; len(raw) > 0; {
		if len(raw) < 12 {
			return delta{}, invalid
		}
		keep, oldLen, newLen := read(raw), read(raw[4:]), read(raw[8:])
		raw = raw[12:]
		if keep < 0 || oldLen < 0 || newLen < 0 || oldLen > len(raw) || newLen > len(raw)-oldLen ||
			keep > oldLeft || keep > newLeft || oldLen > oldLeft-keep || newLen > newLeft-keep ||
			(oldLen == 0 && newLen == 0) {
			return delta{}, invalid
		}
		d.changes = append(d.changes, splice{keep, raw[:oldLen], raw[oldLen : oldLen+newLen]})
		oldLeft -= keep + oldLen
		newLeft -= keep + newLen
		raw = raw[oldLen+newLen:]
	}
	if oldLeft != newLeft {
		return delta{}, invalid
	}
	return d, nil
}

func (d delta) transform(input []byte, reverse bool) ([]byte, error) {
	fromLen, toLen := d.beforeLen, d.afterLen
	if reverse {
		fromLen, toLen = toLen, fromLen
	}
	if len(input) != fromLen {
		return nil, errors.New("DLL length does not match repair delta")
	}
	out := make([]byte, 0, toLen)
	for _, change := range d.changes {
		old, next := change.old, change.new
		if reverse {
			old, next = next, old
		}
		out = append(out, input[:change.keep]...)
		input = input[change.keep:]
		if !bytes.Equal(input[:len(old)], old) {
			return nil, errors.New("DLL bytes do not match repair delta")
		}
		out = append(out, next...)
		input = input[len(old):]
	}
	return append(out, input...), nil
}
