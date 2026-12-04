package device_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/hubloo/colony/internal/colonyfile"
	"github.com/hubloo/colony/internal/device"
)

func TestThePoolOfAProfileIsSharedByTheSameDevice(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "ios-iphone-17-ios-26-1", device.Profile{Platform: "ios", Model: "iPhone 17", Runtime: "iOS 26.1"}.Pool())
	assert.Equal(t, iphonePool, iphone.Pool(), "the services kept make another pool, sorted")
	assert.Equal(t, "ios-ipad-pro-13-inch-m4-ios-26-1", device.Profile{Platform: "ios", Model: "iPad Pro 13-inch (M4)", Runtime: "iOS 26.1"}.Pool())

	pixel := device.ProfileOf(colonyfile.Device{Platform: "android", Image: "system-images;android-36;google_apis;arm64-v8a", Permissions: []string{"camera"}})
	assert.Equal(t, "android-android-36-google-apis-arm64-v8a-pixel-7", pixel.Pool(), "the hardware of a Pixel 7 when the profile names none")
	assert.Equal(t, []string{"camera"}, pixel.Permissions)
	named := device.ProfileOf(colonyfile.Device{Platform: "android", Image: "system-images;android-36;google_apis;arm64-v8a", Profile: "pixel_7"})
	assert.Equal(t, pixel.Pool(), named.Pool(), "naming the default hardware is the same pool")
}

func TestThePoolsAreSizedByTheNamesOfTheProfiles(t *testing.T) {
	t.Parallel()
	s := device.Settings{Pools: map[string]int{"iphone": 1, "pixel": 3}}
	assert.Equal(t, 1, s.Size("iphone"), "the name colony.yaml writes, which an administrator writes too")
	assert.Equal(t, 3, s.Size("pixel"))
	assert.Equal(t, device.DefaultPool, s.Size("ipad"))
	assert.Equal(t, device.DefaultPool, device.Settings{Pools: map[string]int{"iphone": 0}}.Size("iphone"), "never an empty pool")
}
