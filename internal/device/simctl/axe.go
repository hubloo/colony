package simctl

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/hubloo/colony/internal/device"
)

// axeSessionTimeout is what AXe answers when the automation session of a simulator just booted is
// not up yet: asked again, it is.
const axeSessionTimeout = "remote automation session"

func (d *simctl) run(ctx context.Context, args ...string) (string, error) {
	if !d.installed() {
		return "", fmt.Errorf("%w: this Mac lacks AXe, which drives the screens of the simulators: colony doctor --fix", device.ErrNoControl)
	}
	out, err := device.Bounded(ctx, d.exec, d.timeouts.Call, d.axe, args...)
	if err != nil && strings.Contains(err.Error(), axeSessionTimeout) {
		out, err = device.Bounded(ctx, d.exec, d.timeouts.Call, d.axe, args...)
	}
	return out, err
}

// axeNode is an element of the tree AXe describes.
type axeNode struct {
	Type     string    `json:"type"`
	Label    *string   `json:"AXLabel"`
	ID       *string   `json:"AXUniqueId"`
	Value    *string   `json:"AXValue"`
	Frame    axeFrame  `json:"frame"`
	Children []axeNode `json:"children"`
}

type axeFrame struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

func text(s *string) string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(*s)
}

// describe reads the tree AXe describes, and the size of the screen: the frame of the application
// in front, in the points a tap takes.
func describe(data []byte) ([]axeNode, float64, float64, error) {
	var roots []axeNode
	if err := json.Unmarshal(data, &roots); err != nil {
		return nil, 0, 0, fmt.Errorf("read the screen: %w", err)
	}
	if len(roots) == 0 {
		return nil, 0, 0, fmt.Errorf("%w: nothing on the screen tells its size", device.ErrNoControl)
	}
	return roots, roots[0].Frame.Width, roots[0].Frame.Height, nil
}

// elements are the elements of the tree AXe describes that a person reads or taps on the screen:
// those with a label, an id or a value, but the scroll bars, the application itself, and what is
// laid out off the screen (the icons of another page of the home screen, the rows below a scroll).
func elements(data []byte) ([]device.Element, error) {
	roots, w, h, err := describe(data)
	if err != nil {
		return nil, err
	}
	var out []device.Element
	var walk func(n axeNode)
	walk = func(n axeNode) {
		e := device.Element{
			Type: n.Type, Label: text(n.Label), ID: text(n.ID), Value: text(n.Value),
			X: n.Frame.X, Y: n.Frame.Y, W: n.Frame.Width, H: n.Frame.Height,
		}
		bar := n.Type == "Slider" && strings.Contains(e.Label, "scroll bar")
		if (e.Label != "" || e.ID != "" || e.Value != "") && !bar && n.Type != "Application" {
			out = append(out, e)
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	for _, r := range roots {
		walk(r)
	}
	return device.OnScreen(out, w, h), nil
}

// Elements reads the screen of a simulator, a system alert included.
func (d *simctl) Elements(ctx context.Context, id string) ([]device.Element, error) {
	out, err := d.run(ctx, "describe-ui", "--udid", id)
	if err != nil {
		return nil, err
	}
	return elements([]byte(out))
}

func coordinate(v float64) string { return strconv.FormatFloat(v, 'f', 1, 64) }

// TapAt taps a point of the screen of a simulator.
func (d *simctl) TapAt(ctx context.Context, id string, x, y float64) error {
	_, err := d.run(ctx, "tap", "-x", coordinate(x), "-y", coordinate(y), "--udid", id)
	return err
}

// Type types text in the field of the simulator that has the focus.
func (d *simctl) Type(ctx context.Context, id, s string) error {
	_, err := d.run(ctx, "type", "--udid", id, "--", s)
	return err
}

// Swipe swipes across the middle of the screen of a simulator, over most of it.
func (d *simctl) Swipe(ctx context.Context, id, direction string) error {
	if _, _, _, _, err := device.SwipeLine(1, 1, direction); err != nil {
		return err
	}
	out, err := d.run(ctx, "describe-ui", "--udid", id)
	if err != nil {
		return err
	}
	_, w, h, err := describe([]byte(out))
	if err != nil {
		return err
	}
	x1, y1, x2, y2, _ := device.SwipeLine(w, h, direction)
	_, err = d.run(ctx, "swipe", "--start-x", coordinate(x1), "--start-y", coordinate(y1),
		"--end-x", coordinate(x2), "--end-y", coordinate(y2), "--udid", id)
	return err
}

// Press presses the home button of a simulator, or goes back as iOS does: a swipe from the left
// edge.
func (d *simctl) Press(ctx context.Context, id, button string) error {
	var err error
	switch button {
	case device.ButtonHome:
		_, err = d.run(ctx, "button", "home", "--udid", id)
	case device.ButtonBack:
		_, err = d.run(ctx, "gesture", "swipe-from-left-edge", "--udid", id)
	default:
		return fmt.Errorf("%w: press home or back, not %q", device.ErrNoControl, button)
	}
	return err
}
