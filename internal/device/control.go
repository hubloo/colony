package device

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
)

// Errors of the control of a device.
var (
	// ErrNoElement is returned when nothing on the screen matches what a tap names.
	ErrNoElement = errors.New("NO_ELEMENT")
	// ErrAmbiguous is returned when several elements match what a tap names.
	ErrAmbiguous = errors.New("AMBIGUOUS_ELEMENT")
	// ErrNoControl is returned when the Mac lacks the tool driving the screens of a platform, or a
	// request names a gesture or a button there is not.
	ErrNoControl = errors.New("NO_DEVICE_CONTROL")
)

// Element is a thing on the screen of a device, as its accessibility tells it: its kind, its label
// (the text it shows, or its accessibility label), its id (the testID of React Native, the
// accessibilityIdentifier of iOS, the resource-id of Android), its value, and its frame, in the
// coordinates a tap takes.
type Element struct {
	Type  string
	Label string
	ID    string
	Value string
	X, Y  float64
	W, H  float64
}

// Center is where a tap on the element lands.
func (e Element) Center() (float64, float64) { return e.X + e.W/2, e.Y + e.H/2 }

// String is the element on one line: its kind, its label, its id and value when it has them, and
// where a tap lands.
func (e Element) String() string {
	var b strings.Builder
	b.WriteString(e.Type)
	if e.Label != "" {
		fmt.Fprintf(&b, " %q", e.Label)
	}
	if e.ID != "" {
		b.WriteString(" id=" + e.ID)
	}
	if e.Value != "" && e.Value != e.Label {
		fmt.Fprintf(&b, " value=%q", e.Value)
	}
	x, y := e.Center()
	fmt.Fprintf(&b, " at %.0f,%.0f", x, y)
	return b.String()
}

// OnScreen keeps the elements a person sees on a screen of width w and height h: those with a size,
// at least partly within it. An accessibility tree also tells what is laid out off the screen (the
// icons of another page of the home screen, the rows below a scroll), which no tap reaches.
func OnScreen(elements []Element, w, h float64) []Element {
	return slices.DeleteFunc(slices.Clone(elements), func(e Element) bool {
		return e.W <= 0 || e.H <= 0 || e.X >= w || e.Y >= h || e.X+e.W <= 0 || e.Y+e.H <= 0
	})
}

// Directions of a swipe: where the finger goes. A swipe up shows what is below.
const (
	SwipeUp    = "up"
	SwipeDown  = "down"
	SwipeLeft  = "left"
	SwipeRight = "right"
)

// Buttons a press names.
const (
	ButtonHome = "home"
	ButtonBack = "back"
)

// Screen drives the screen of a device: it reads what is shown, taps, types, swipes and presses
// its buttons, as a person would, system alerts included.
type Screen interface {
	// Elements are what the screen shows, in the order of its accessibility: never what is laid
	// out off it.
	Elements(ctx context.Context, id string) ([]Element, error)
	// TapAt taps a point of the screen.
	TapAt(ctx context.Context, id string, x, y float64) error
	// Type types text in the field that has the focus.
	Type(ctx context.Context, id, text string) error
	// Swipe swipes across the screen in a direction (SwipeUp…).
	Swipe(ctx context.Context, id, direction string) error
	// Press presses a button of the device (ButtonHome, ButtonBack).
	Press(ctx context.Context, id, button string) error
}

// SwipeLine is where a swipe of a direction starts and ends on a screen of width w and height h:
// across its middle, over most of it.
func SwipeLine(w, h float64, direction string) (x1, y1, x2, y2 float64, err error) {
	switch direction {
	case SwipeUp:
		return w / 2, h * 0.75, w / 2, h * 0.25, nil
	case SwipeDown:
		return w / 2, h * 0.25, w / 2, h * 0.75, nil
	case SwipeLeft:
		return w * 0.8, h / 2, w * 0.2, h / 2, nil
	case SwipeRight:
		return w * 0.2, h / 2, w * 0.8, h / 2, nil
	}
	return 0, 0, 0, 0, fmt.Errorf("%w: swipe up, down, left or right, not %q", ErrNoControl, direction)
}

// normalized is a text as a person reads it: no case, the curly quotes and apostrophes of the
// system straight, spaces as one.
func normalized(s string) string {
	s = strings.NewReplacer("’", "'", "‘", "'", "“", `"`, "”", `"`, " ", " ", " ", " ").Replace(s)
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

// words are the words of a text as a person reads it: letters, digits and apostrophes, the rest
// between them.
func words(s string) []string {
	return strings.FieldsFunc(normalized(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '\''
	})
}

// holds says whether the words of a label hold those of a name, in a row: "use your location" is in
// "Allow “Maps” to use your location?", while "low" is not in "Allow Once".
func holds(label, name []string) bool {
	if len(name) == 0 {
		return false
	}
	for i := 0; i+len(name) <= len(label); i++ {
		if slices.Equal(label[i:i+len(name)], name) {
			return true
		}
	}
	return false
}

// Find is the element a tap names (docs/devices.md, Driving a screen): by its id, else its label,
// else its value, each whole (case, curly quotes and spaces aside); else the label holding its
// words, as whole words in a row. The first of these that matches decides; when it matches several
// elements, the tie-break of one picks one or refuses the name as ambiguous.
func Find(elements []Element, name string) (Element, error) {
	want := normalized(name)
	if want == "" {
		return Element{}, fmt.Errorf("%w: name a label, an id or a point", ErrNoElement)
	}
	for _, field := range []func(Element) string{
		func(e Element) string { return e.ID },
		func(e Element) string { return e.Label },
		func(e Element) string { return e.Value },
	} {
		var found []Element
		for _, e := range elements {
			if normalized(field(e)) == want {
				found = append(found, e)
			}
		}
		if len(found) > 0 {
			return one(found, name)
		}
	}
	wanted := words(name)
	var holding []Element
	for _, e := range elements {
		if holds(words(e.Label), wanted) {
			holding = append(holding, e)
		}
	}
	if len(holding) == 0 {
		return Element{}, fmt.Errorf("%w: nothing on the screen is %q (colony device ui lists what is there)", ErrNoElement, name)
	}
	return one(holding, name)
}

// one is the element a tap takes among those matching a name alike, by the tie-break of
// docs/devices.md: the one alone, else the one button among them, else the place they all share (an
// element told twice, by its label and by its text); otherwise the name is ambiguous.
func one(found []Element, name string) (Element, error) {
	if len(found) == 1 {
		return found[0], nil
	}
	var buttons []Element
	for _, e := range found {
		if strings.EqualFold(e.Type, "Button") {
			buttons = append(buttons, e)
		}
	}
	if len(buttons) == 1 {
		return buttons[0], nil
	}
	fx, fy := found[0].Center()
	if !slices.ContainsFunc(found[1:], func(e Element) bool {
		ex, ey := e.Center()
		return ex != fx || ey != fy
	}) {
		return found[0], nil
	}
	lines := make([]string, 0, len(found))
	for _, e := range found {
		lines = append(lines, e.String())
	}
	return Element{}, fmt.Errorf("%w: %d elements are %q, tap one by its id or its point: %s", ErrAmbiguous, len(found), name, strings.Join(lines, "; "))
}
