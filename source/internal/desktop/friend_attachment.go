package desktop

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"image"
	"image/png"
	"io"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	friendAttachmentLimit = 48 << 10
	friendPNGByteLimit    = 34 << 10
	friendPNGWidth        = 360
	friendPNGHeight       = 220
)

var (
	friendAttachmentError = errors.New("unsupported diagnostic attachment")
	friendPathText        = regexp.MustCompile(`(?i)(?:[a-z]:[\\/]|\\\\|(?:^|[\s(:="'=!])(?:/|~[/\\]))[^\r\n"'<>]*`)
	friendLinkText        = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s"'<>]+`)
	friendAddressText     = regexp.MustCompile(`\b(?:[0-9]{1,3}\.){3}[0-9]{1,3}\b|\b7656119[0-9]{10}\b`)
	friendSecretLine      = regexp.MustCompile(`(?i)\b(?:password|secret|token|api[-_ ]?key|authorization|invite[-_ ]?code|connection[-_ ]?code|cookie|credential)\b[^\n]*`)
)

type friendAttachmentPayload struct {
	Kind string `json:"kind"`
	Mod  string `json:"mod,omitempty"`
	Text string `json:"text,omitempty"`
	PNG  string `json:"png,omitempty"`
}

func (a *App) friendAttachment(rootPath, gameSession, id, kind string) (json.RawMessage, error) {
	a.mu.Lock()
	selected := a.runtimeRootLocked()
	a.mu.Unlock()
	if selected == "" || selected != rootPath || !bindingSessionID.MatchString(gameSession) {
		return nil, friendAttachmentError
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return nil, errors.New("could not read the current game profile")
	}
	defer root.Close()
	now := time.Now()
	bindings, err := readBindings(root, now)
	if err != nil || bindings.Session != gameSession || now.Sub(time.Unix(bindings.Generated, 0)) > bindingMaxAge {
		return nil, errors.New("the active game session has changed")
	}
	attachment := friendAttachmentPayload{Kind: kind}
	switch kind {
	case "log", "screenshot":
		if !draftID.MatchString(id) {
			return nil, errors.New("choose a report draft with the requested attachment")
		}
		d, err := readFriendDraft(root, id)
		if err != nil {
			return nil, errors.New("could not read this report draft")
		}
		fields := a.reportFields(d.Kind, d.Mod, "", d.Log, "")
		attachment.Mod = boundedFriendText(fields["mod"], 240, false)
		if kind == "log" {
			attachment.Text = boundedFriendText(fields["log"], logLimit, true)
			if attachment.Text == "" {
				return nil, errors.New("this report draft has no log excerpt")
			}
		} else {
			if d.Screenshot != id+".png" {
				return nil, errors.New("this report draft has no screenshot")
			}
			raw, found, err := readF7File(root, outbox+"/"+id+".png", pngLimit)
			if err != nil || !found {
				return nil, errors.New("could not read the screenshot from this report draft")
			}
			raw, err = friendScreenshot(raw)
			if err != nil {
				return nil, err
			}
			attachment.PNG = base64.StdEncoding.EncodeToString(raw)
		}
	case "settings":
		if id != "" {
			return nil, friendAttachmentError
		}
		attachment.Text, err = friendSettings(root)
		if err != nil {
			return nil, err
		}
	default:
		return nil, friendAttachmentError
	}
	raw, err := json.Marshal(attachment)
	if err != nil {
		return nil, friendAttachmentError
	}
	return validateFriendAttachment(raw)
}

func readFriendDraft(root *os.Root, id string) (draft, error) {
	var d draft
	for _, folder := range []string{"PlayerSync", outbox} {
		if err := configDirectory(root, folder); err != nil {
			return d, err
		}
	}
	raw, found, err := readF7File(root, outbox+"/"+id+".json", 96<<10)
	if err != nil || !found || json.Unmarshal(raw, &d) != nil || d.ID != id ||
		(d.Kind != "bug" && d.Kind != "repair") || len(d.Mod) > 240 || len(d.Log) > logLimit {
		return draft{}, friendAttachmentError
	}
	return d, nil
}

func boundedFriendText(s string, maximum int, lines bool) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.Map(func(r rune) rune {
		if (r == '\n' || r == '\t') && lines {
			return r
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s)
	s = redact(friendSecretLine.ReplaceAllString(s, "[private detail removed]"))
	s = friendLinkText.ReplaceAllString(s, "[link removed]")
	s = friendPathText.ReplaceAllString(s, " [path removed]")
	s = friendAddressText.ReplaceAllString(s, "[address removed]")
	if len(s) > maximum {
		s = s[:maximum]
		for !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	return strings.TrimSpace(s)
}

func validateFriendAttachment(body json.RawMessage) (json.RawMessage, error) {
	if len(body) == 0 || len(body) > friendAttachmentLimit || !utf8.Valid(body) {
		return nil, friendAttachmentError
	}
	var attachment friendAttachmentPayload
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&attachment); err != nil {
		return nil, friendAttachmentError
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, friendAttachmentError
	}
	if len(attachment.Mod) > 240 || len(attachment.Text) > logLimit {
		return nil, friendAttachmentError
	}
	attachment.Mod = boundedFriendText(attachment.Mod, 240, false)
	switch attachment.Kind {
	case "log":
		attachment.Text = boundedFriendText(attachment.Text, logLimit, true)
		if attachment.Text == "" || attachment.PNG != "" {
			return nil, friendAttachmentError
		}
	case "screenshot":
		pixels, err := base64.StdEncoding.Strict().DecodeString(attachment.PNG)
		if err != nil || attachment.Text != "" || len(pixels) > friendPNGByteLimit {
			return nil, friendAttachmentError
		}
		if !validFriendScreenshot(pixels) {
			return nil, friendAttachmentError
		}
		attachment.PNG = base64.StdEncoding.EncodeToString(pixels)
	case "settings":
		if attachment.Mod != "" || attachment.PNG != "" || !validFriendSettings(attachment.Text) {
			return nil, friendAttachmentError
		}
	default:
		return nil, friendAttachmentError
	}
	out, err := json.Marshal(attachment)
	if err != nil || len(out) > friendAttachmentLimit {
		return nil, friendAttachmentError
	}
	return out, nil
}

func friendAttachmentDigest(body json.RawMessage) string {
	return setupDigest(body)
}

// The sender emits only image header, pixel data and end chunks from its
// re-encoded PNG. The receiver checks this format without recompressing pixels.
func validFriendScreenshot(raw []byte) bool {
	if !bytes.HasPrefix(raw, []byte("\x89PNG\r\n\x1a\n")) {
		return false
	}
	header, data := false, false
	for chunks := raw[8:]; len(chunks) >= 12; {
		size := binary.BigEndian.Uint32(chunks[:4])
		if size > uint32(len(chunks)-12) {
			return false
		}
		end := int(size) + 8
		if crc32.ChecksumIEEE(chunks[4:end]) != binary.BigEndian.Uint32(chunks[end:end+4]) {
			return false
		}
		switch string(chunks[4:8]) {
		case "IHDR":
			if header || size != 13 {
				return false
			}
			header = true
		case "IDAT":
			if !header {
				return false
			}
			data = data || size > 0
		case "IEND":
			if !data || size != 0 || len(chunks) != 12 {
				return false
			}
			_, err := decodeFriendPNG(raw, friendPNGWidth, friendPNGHeight, friendPNGWidth*friendPNGHeight)
			return err == nil
		default:
			return false
		}
		chunks = chunks[end+4:]
	}
	return false
}

func decodeFriendPNG(raw []byte, maxWidth, maxHeight, maxPixels int) (image.Image, error) {
	cfg, err := png.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > maxWidth ||
		cfg.Height > maxHeight || cfg.Width*cfg.Height > maxPixels {
		return nil, errors.New("unsupported or oversized diagnostic screenshot")
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, errors.New("could not decode the report screenshot")
	}
	return img, nil
}

func encodeFriendPNG(img image.Image, width, height int) ([]byte, error) {
	source := img.Bounds()
	thumb := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			thumb.Set(x, y, img.At(source.Min.X+x*source.Dx()/width, source.Min.Y+y*source.Dy()/height))
		}
	}
	var output bytes.Buffer
	err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&output, thumb)
	return output.Bytes(), err
}

func friendScreenshot(raw []byte) ([]byte, error) {
	img, err := decodeFriendPNG(raw, 4096, 4096, 1000000)
	if err != nil {
		return nil, err
	}
	width, height := img.Bounds().Dx(), img.Bounds().Dy()
	if width > friendPNGWidth {
		height = max(1, height*friendPNGWidth/width)
		width = friendPNGWidth
	}
	if height > friendPNGHeight {
		width = max(1, width*friendPNGHeight/height)
		height = friendPNGHeight
	}
	for attempts := 0; attempts < 8; attempts++ {
		encoded, err := encodeFriendPNG(img, width, height)
		if err != nil {
			return nil, errors.New("could not prepare the report screenshot")
		}
		if len(encoded) <= friendPNGByteLimit {
			return encoded, nil
		}
		width, height = max(1, width*3/4), max(1, height*3/4)
	}
	return nil, errors.New("the report screenshot could not fit the Steam attachment limit")
}
