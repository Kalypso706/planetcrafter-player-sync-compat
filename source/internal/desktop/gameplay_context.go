package desktop

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strconv"
)

const (
	gameplayContextVersion = 1
	gameplayContextMaxJSON = 512
	gameplayContextMaxMask = 1<<14 - 1
)

// These are the bridge's fixed family masks and enum values. No game text,
// identifiers, timestamps or position data can enter the attachment.
type gameplayContext struct {
	Version   uint16 `json:"version"`
	Frames    uint16 `json:"frames"`
	Signals   uint16 `json:"signals"`
	Exception uint16 `json:"exception"`
	Coverage  uint16 `json:"coverage"`
	Recent    uint16 `json:"recent"`
	Immediate uint16 `json:"immediate"`
	Loading   uint16 `json:"loading"`
}

func (c gameplayContext) valid() bool {
	return c.Version == gameplayContextVersion && c.Frames <= gameplayContextMaxMask &&
		c.Signals <= gameplayContextMaxMask && c.Coverage <= gameplayContextMaxMask &&
		c.Exception <= 6 && c.Loading <= 3 &&
		c.Recent&^c.Coverage == 0 && c.Immediate&^c.Recent == 0 &&
		(c.Frames|c.Signals|c.Recent != 0 || c.Loading >= 2)
}

// A pointer would silently accept explicit null as absence. Keeping presence
// also detects a second gameplayContext field in the outer request.
type gameplayContextField struct {
	value   *gameplayContext
	invalid bool
}

func (f gameplayContextField) IsZero() bool { return f.value == nil && !f.invalid }

func (f gameplayContextField) MarshalJSON() ([]byte, error) {
	return json.Marshal(f.value)
}

func (f *gameplayContextField) UnmarshalJSON(data []byte) error {
	if f.value != nil || f.invalid {
		f.value, f.invalid = nil, true
	} else {
		f.value = decodeGameplayContext(data)
		f.invalid = f.value == nil
	}
	// Let the report handler count a recognized but invalid attachment.
	return nil
}

func decodeGameplayContext(data []byte) *gameplayContext {
	if len(data) > gameplayContextMaxJSON {
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if open, err := d.Token(); err != nil || open != json.Delim('{') {
		return nil
	}
	var c gameplayContext
	names := [...]string{"version", "frames", "signals", "exception", "coverage", "recent", "immediate", "loading"}
	values := [len(names)]*uint16{&c.Version, &c.Frames, &c.Signals, &c.Exception, &c.Coverage, &c.Recent, &c.Immediate, &c.Loading}
	var seen uint16
	for d.More() {
		key, err := d.Token()
		name, isName := key.(string)
		if err != nil || !isName {
			return nil
		}
		index := slices.Index(names[:], name)
		if index < 0 {
			return nil
		}
		bit := uint16(1) << index
		if seen&bit != 0 {
			return nil
		}
		token, err := d.Token()
		number, isNumber := token.(json.Number)
		if err != nil || !isNumber {
			return nil
		}
		value, err := strconv.ParseUint(string(number), 10, 16)
		if err != nil {
			return nil
		}
		*values[index] = uint16(value)
		seen |= bit
	}
	if close, err := d.Token(); err != nil || close != json.Delim('}') {
		return nil
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) || seen != 1<<len(names)-1 || !c.valid() {
		return nil
	}
	return &c
}
