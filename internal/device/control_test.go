package device_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/device"
)

// An alert of iOS asking for the location over an app: its buttons, a field, and the alert.
var alert = []device.Element{
	{Type: "StaticText", Label: "17:17", X: 43, Y: 15, W: 40, H: 20},
	{Type: "Button", Label: "Maintenance", ID: "maintenance-tab", X: 100, Y: 780, W: 80, H: 40},
	{Type: "TextField", Label: "Email", ID: "login-email-input", Value: "rider@example.test", X: 20, Y: 200, W: 350, H: 44},
	{Type: "Sheet", Label: "Allow “Maps” to use your location?", X: 35, Y: 245, W: 320, H: 366},
	{Type: "Button", Label: "Allow Once", X: 51, Y: 435, W: 288, H: 48},
	{Type: "Button", Label: "Don’t Allow", X: 51, Y: 547, W: 288, H: 48},
}

func TestATapFindsWhatItNamesAsAPersonWritesIt(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{
		"maintenance-tab":    "Maintenance",
		"maintenance":        "Maintenance",
		"Don't Allow":        "Don’t Allow",
		"  DON'T   allow ":   "Don’t Allow",
		"rider@example.test": "Email",
		"use your location":  "Allow “Maps” to use your location?",
		"maps":               "Allow “Maps” to use your location?",
	} {
		e, err := device.Find(alert, name)
		require.NoError(t, err, name)
		assert.Equal(t, want, e.Label, name)
	}
	_, err := device.Find(alert, "Allow")
	require.ErrorIs(t, err, device.ErrAmbiguous, "two buttons hold the word")
	assert.Contains(t, err.Error(), `Button "Allow Once" at 195,459`)
	_, err = device.Find(alert, "Settings")
	require.ErrorIs(t, err, device.ErrNoElement)
	assert.Contains(t, err.Error(), "colony device ui")
	_, err = device.Find(alert, "  ")
	require.ErrorIs(t, err, device.ErrNoElement)
}

func TestATapMatchesWholeWords(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"low", "llow once", "intenance", "Allow Onc", "your loc"} {
		_, err := device.Find(alert, name)
		require.ErrorIs(t, err, device.ErrNoElement, "%q is part of a word, never a word", name)
	}
	e, err := device.Find(alert, "once")
	require.NoError(t, err)
	assert.Equal(t, "Allow Once", e.Label)
	e, err = device.Find([]device.Element{{Type: "Button", Label: "Don’t Allow", W: 1, H: 1}}, "don't")
	require.NoError(t, err, "an apostrophe is part of its word, curly or straight")
	assert.Equal(t, "Don’t Allow", e.Label)
}

func TestTheTieBreakOfATap(t *testing.T) {
	t.Parallel()
	label := device.Element{Type: "StaticText", Label: "OK", X: 10, Y: 10, W: 20, H: 20}
	button := device.Element{Type: "Button", Label: "OK", X: 10, Y: 10, W: 20, H: 20}
	elsewhere := device.Element{Type: "StaticText", Label: "OK", X: 0, Y: 90, W: 4, H: 4}

	e, err := device.Find([]device.Element{label, button, elsewhere}, "ok")
	require.NoError(t, err)
	assert.Equal(t, "Button", e.Type, "a button alone among the matches is the one")

	e, err = device.Find([]device.Element{label, {Type: "Other", Label: "OK", X: 10, Y: 10, W: 20, H: 20}}, "ok")
	require.NoError(t, err, "one element told twice is one place to tap")
	assert.Equal(t, label, e)

	_, err = device.Find([]device.Element{label, elsewhere}, "ok")
	require.ErrorIs(t, err, device.ErrAmbiguous, "no button and two places")
	_, err = device.Find([]device.Element{button, {Type: "Button", Label: "OK", X: 300, Y: 10, W: 20, H: 20}}, "ok")
	require.ErrorIs(t, err, device.ErrAmbiguous, "two buttons in two places")

	e, err = device.Find([]device.Element{{Type: "Button", Label: "login", W: 1, H: 1}, {Type: "Button", ID: "login", X: 50, W: 1, H: 1}}, "login")
	require.NoError(t, err, "an id first, whatever the labels")
	assert.Equal(t, "login", e.ID)
}

func TestTheScreenIsWhatAPersonSees(t *testing.T) {
	t.Parallel()
	elements := []device.Element{
		{Label: "shown", X: 10, Y: 10, W: 10, H: 10},
		{Label: "half out", X: 385, Y: 10, W: 10, H: 10},
		{Label: "another page", X: 400, Y: 10, W: 60, H: 60},
		{Label: "below", X: 10, Y: 900, W: 10, H: 10},
		{Label: "above", X: 10, Y: -40, W: 10, H: 10},
		{Label: "no size", X: 10, Y: 10},
	}
	var shown []string
	for _, e := range device.OnScreen(elements, 390, 844) {
		shown = append(shown, e.Label)
	}
	assert.Equal(t, []string{"shown", "half out"}, shown)
	assert.Len(t, elements, 6, "the list it was given untouched")
}

func TestAnElementOnOneLine(t *testing.T) {
	t.Parallel()
	assert.Equal(t, `TextField "Email" id=login-email-input value="rider@example.test" at 195,222`, alert[2].String())
	assert.Equal(t, `Button "OK" at 20,20`, device.Element{Type: "Button", Label: "OK", Value: "OK", X: 10, Y: 10, W: 20, H: 20}.String())
}

func TestASwipeCrossesTheMiddleOfTheScreen(t *testing.T) {
	t.Parallel()
	for direction, want := range map[string][4]float64{
		device.SwipeUp:    {50, 150, 50, 50},
		device.SwipeDown:  {50, 50, 50, 150},
		device.SwipeLeft:  {80, 100, 20, 100},
		device.SwipeRight: {20, 100, 80, 100},
	} {
		x1, y1, x2, y2, err := device.SwipeLine(100, 200, direction)
		require.NoError(t, err)
		assert.Equal(t, want, [4]float64{x1, y1, x2, y2}, direction)
	}
	_, _, _, _, err := device.SwipeLine(100, 200, "sideways")
	require.ErrorIs(t, err, device.ErrNoControl)
}
