package androidsdk

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"github.com/hubloo/colony/internal/device"
)

// Elements reads the screen of an emulator through uiautomator, a system dialog included.
func (d *androidsdk) Elements(ctx context.Context, id string) ([]device.Element, error) {
	serial, err := d.Serial(ctx, id)
	if err != nil {
		return nil, err
	}
	out, err := d.on(ctx, serial, "exec-out", "uiautomator", "dump", "/dev/tty")
	if err != nil {
		return nil, err
	}
	return elements([]byte(out))
}

var bounds = regexp.MustCompile(`^\[(-?\d+),(-?\d+)\]\[(-?\d+),(-?\d+)\]$`)

// elements are the nodes of a dump of uiautomator a person reads or taps on the screen: those with
// a text, a description or an id, within the bounds of the first node, the screen. Its ids lose the
// package they are of (com.example:id/login is login), as the testID of React Native is.
func elements(dump []byte) ([]device.Element, error) {
	// uiautomator says where it dumped after the XML.
	if end := bytes.LastIndex(dump, []byte("</hierarchy>")); end >= 0 {
		dump = dump[:end+len("</hierarchy>")]
	}
	dec := xml.NewDecoder(bytes.NewReader(dump))
	var out []device.Element
	var screen *device.Element
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read the screen: %w", err)
		}
		start, ok := tok.(xml.StartElement)
		if !ok || start.Name.Local != "node" {
			continue
		}
		attr := map[string]string{}
		for _, a := range start.Attr {
			attr[a.Name.Local] = a.Value
		}
		m := bounds.FindStringSubmatch(attr["bounds"])
		if m == nil {
			continue
		}
		var n [4]float64
		for i := range n {
			n[i], _ = strconv.ParseFloat(m[i+1], 64)
		}
		kind := attr["class"]
		kind = kind[strings.LastIndex(kind, ".")+1:]
		e := device.Element{Type: kind, X: n[0], Y: n[1], W: n[2] - n[0], H: n[3] - n[1]}
		if screen == nil {
			screen = &e
		}
		e.Label = strings.TrimSpace(attr["text"])
		if e.Label == "" {
			e.Label = strings.TrimSpace(attr["content-desc"])
		}
		e.ID = attr["resource-id"]
		if i := strings.Index(e.ID, ":id/"); i >= 0 {
			e.ID = e.ID[i+len(":id/"):]
		}
		if e.Label == "" && e.ID == "" {
			continue
		}
		out = append(out, e)
	}
	if screen == nil {
		return out, nil
	}
	return device.OnScreen(out, screen.X+screen.W, screen.Y+screen.H), nil
}

// TapAt taps a point of the screen of an emulator, in its pixels.
func (d *androidsdk) TapAt(ctx context.Context, id string, x, y float64) error {
	serial, err := d.Serial(ctx, id)
	if err != nil {
		return err
	}
	_, err = d.on(ctx, serial, "shell", "input", "tap", strconv.Itoa(int(x)), strconv.Itoa(int(y)))
	return err
}

// Type types text in the field of the emulator that has the focus: adb types ASCII only.
func (d *androidsdk) Type(ctx context.Context, id, s string) error {
	for _, r := range s {
		if r > 126 || r < 32 {
			return fmt.Errorf("%w: adb types ASCII only, without %q", device.ErrNoControl, r)
		}
	}
	serial, err := d.Serial(ctx, id)
	if err != nil {
		return err
	}
	// input reads a space as %s; the shell of the device reads the rest quoted.
	arg := "'" + strings.ReplaceAll(strings.ReplaceAll(s, " ", "%s"), "'", `'\''`) + "'"
	_, err = d.on(ctx, serial, "shell", "input", "text", arg)
	return err
}

var screenSize = regexp.MustCompile(`(?m)^(?:Override|Physical) size: (\d+)x(\d+)`)

// Swipe swipes across the middle of the screen of an emulator, over most of it.
func (d *androidsdk) Swipe(ctx context.Context, id, direction string) error {
	if _, _, _, _, err := device.SwipeLine(1, 1, direction); err != nil {
		return err
	}
	serial, err := d.Serial(ctx, id)
	if err != nil {
		return err
	}
	out, err := d.on(ctx, serial, "shell", "wm", "size")
	if err != nil {
		return err
	}
	sizes := screenSize.FindAllStringSubmatch(out, -1)
	if len(sizes) == 0 {
		return fmt.Errorf("the size of the screen: %q", out)
	}
	// An override, listed last, is the size the apps get.
	size := sizes[len(sizes)-1]
	w, _ := strconv.ParseFloat(size[1], 64)
	h, _ := strconv.ParseFloat(size[2], 64)
	x1, y1, x2, y2, _ := device.SwipeLine(w, h, direction)
	_, err = d.on(ctx, serial, "shell", "input", "swipe",
		strconv.Itoa(int(x1)), strconv.Itoa(int(y1)), strconv.Itoa(int(x2)), strconv.Itoa(int(y2)), "300")
	return err
}

// Press presses the home or the back button of an emulator.
func (d *androidsdk) Press(ctx context.Context, id, button string) error {
	key := map[string]string{device.ButtonHome: "KEYCODE_HOME", device.ButtonBack: "KEYCODE_BACK"}[button]
	if key == "" {
		return fmt.Errorf("%w: press home or back, not %q", device.ErrNoControl, button)
	}
	serial, err := d.Serial(ctx, id)
	if err != nil {
		return err
	}
	_, err = d.on(ctx, serial, "shell", "input", "keyevent", key)
	return err
}
