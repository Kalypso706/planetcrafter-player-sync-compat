package desktop

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
	"time"
)

const friendDraftID = "b5e1df708c59d4f3408929c3fb483d2a"

func friendAttachmentFixture(t *testing.T) (*App, func(string, string) (json.RawMessage, error)) {
	t.Helper()
	root := temporaryRoot(t)
	if err := root.MkdirAll(outbox, 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.MkdirAll("config", 0700); err != nil {
		t.Fatal(err)
	}
	write := func(path string, data []byte) {
		t.Helper()
		if err := root.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("PlayerSync/bindings.json", bindingFixture(t, time.Now(), 1))
	draft := draft{ID: friendDraftID, Kind: "bug", Mod: "Example", Log: strings.Join([]string{
		"NullReferenceException during craft",
		"at BuildStation.Run in /tmp/visible-build/private.dll:101",
		"account diagnostic@example.invalid invite code=join-here",
		"connection 192.0.2.19",
	}, "\n"), Screenshot: friendDraftID + ".png"}
	raw, err := json.Marshal(draft)
	if err != nil {
		t.Fatal(err)
	}
	write(outbox+"/"+friendDraftID+".json", raw)
	img := image.NewNRGBA(image.Rect(0, 0, 640, 480))
	for y := range img.Bounds().Dy() {
		for x := range img.Bounds().Dx() {
			img.SetNRGBA(x, y, color.NRGBA{R: byte(x), G: byte(y), B: byte(x ^ y), A: 255})
		}
	}
	var rendered bytes.Buffer
	if err := png.Encode(&rendered, img); err != nil {
		t.Fatal(err)
	}
	write(outbox+"/"+friendDraftID+".png", append(rendered.Bytes(), []byte("EXTRA_NONIMAGE_BYTES")...))
	write("config/local.planetcrafter.rovergears.cfg", []byte("[General]\nEnabled = True\nToken = secret-value\n[Speed]\nTrailPercent = 50\nLowPercent = 9999\n"))
	app, err := New(Options{Dir: t.TempDir(), Root: root.Name(), Address: "127.0.0.1:48120"})
	if err != nil {
		t.Fatal(err)
	}
	return app, func(id, kind string) (json.RawMessage, error) {
		return app.friendAttachment(root.Name(), bindingTestSession, id, kind)
	}
}

func TestFriendAttachmentSharesOnlyRedactedSelectedExcerpt(t *testing.T) {
	app, prepare := friendAttachmentFixture(t)
	body, err := prepare(friendDraftID, "log")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(body, []byte("NullReferenceException")) {
		t.Fatal("selected log context was lost")
	}
	for _, private := range []string{"private.dll", "visible-build", "diagnostic@", "join-here", "192.0.2.19", friendDraftID} {
		if bytes.Contains(body, []byte(private)) {
			t.Fatalf("excerpt contains private detail %q", private)
		}
	}
	again, err := prepare(friendDraftID, "log")
	if err != nil || friendAttachmentDigest(body) != friendAttachmentDigest(again) {
		t.Fatal("preview and unchanged send produced different digests")
	}
	if _, err := prepare("../settings", "log"); err == nil {
		t.Fatal("accepted a path in place of a draft")
	}
	if _, err := app.friendAttachment(app.config.Root, strings.Repeat("0", 32), friendDraftID, "log"); err == nil {
		t.Fatal("accepted a different game session")
	}
}

func TestFriendAttachmentCompressesScreenshotAndDropsNonImageBytes(t *testing.T) {
	_, prepare := friendAttachmentFixture(t)
	body, err := prepare(friendDraftID, "screenshot")
	if err != nil {
		t.Fatal(err)
	}
	var p friendAttachmentPayload
	if err := json.Unmarshal(body, &p); err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(p.PNG)
	if err != nil || len(raw) > friendPNGByteLimit || p.Text != "" || bytes.Contains(raw, []byte("EXTRA_NONIMAGE_BYTES")) {
		t.Fatal("unexpected screenshot payload")
	}
	img, err := decodeFriendPNG(raw, friendPNGWidth, friendPNGHeight, friendPNGWidth*friendPNGHeight)
	if err != nil || img.Bounds().Dx() < 1 {
		t.Fatal("could not decode the bounded screenshot")
	}
	again, err := validateFriendAttachment(body)
	if err != nil || !bytes.Equal(body, again) {
		t.Fatal("receiving the screenshot changed the preview")
	}
	p.PNG = base64.StdEncoding.EncodeToString(append(raw, byte('X')))
	trailing, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := validateFriendAttachment(trailing); err == nil {
		t.Fatal("accepted trailing bytes after the PNG")
	}
}

func TestFriendAttachmentSettingsAreLimitedToKnownFields(t *testing.T) {
	_, prepare := friendAttachmentFixture(t)
	body, err := prepare("", "settings")
	if err != nil {
		t.Fatal(err)
	}
	var p friendAttachmentPayload
	if err := json.Unmarshal(body, &p); err != nil {
		t.Fatal(err)
	}
	if p.Text != "Rover Gears · Enabled = true\nRover Gears · TrailPercent = 50" || p.Mod != "" || p.PNG != "" {
		t.Fatalf("unexpected shared settings %s", body)
	}
	for _, invalid := range []string{
		`{"kind":"settings","text":"Rover Gears · Token = example"}`,
		`{"kind":"settings","text":"Rover Gears · TrailPercent = 9999"}`,
		`{"kind":"log","text":"hello","path":"/etc/passwd"}`,
		`{"kind":"screenshot","png":"YWJj"}`,
		`{"kind":"log","text":"hello"} {"kind":"log","text":"bye"}`,
	} {
		if _, err := validateFriendAttachment(json.RawMessage(invalid)); err == nil {
			t.Errorf("accepted invalid attachment %s", invalid)
		}
	}
}
