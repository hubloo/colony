package colonyfile_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/hubloo/colony/internal/colonyfile"
)

func TestTheLineOfMetro(t *testing.T) {
	t.Parallel()
	expo := colonyfile.Metro{Framework: "expo", CPU: 1, Memory: 1 << 30}.Process()
	assert.Contains(t, expo.Run, "exec pnpm exec expo start --dev-client --localhost --port ${ports.metro}")
	assert.Contains(t, expo.Run, `NODE_OPTIONS="$NODE_OPTIONS --dns-result-order=ipv4first"`, "on IPv4, as the app reaches it")
	assert.Contains(t, expo.Run, `TMPDIR="$COLONY_CACHE/metro"`, "its transform cache is the repository's")
	rn := colonyfile.Metro{Framework: "react-native"}.Process()
	assert.Contains(t, rn.Run, "exec pnpm exec react-native start --host 127.0.0.1 --port ${ports.metro}")
	assert.Equal(t, "/status", rn.Ready)
	assert.Equal(t, "metro", rn.Port)
	assert.Empty(t, (&colonyfile.File{}).AllProcesses())
}

func TestAllProcessesHoldMetro(t *testing.T) {
	t.Parallel()
	assert.Contains(t, load(t, "mobile.yaml").AllProcesses(), colonyfile.MetroProcess)
	assert.Len(t, load(t, "backend.yaml").AllProcesses(), 3, "no metro: the processes of the file")
}

func TestWhatIsNeverCached(t *testing.T) {
	t.Parallel()
	off := false
	assert.True(t, colonyfile.Command{Run: "x"}.Cached())
	assert.False(t, colonyfile.Command{Run: "x", Cache: &off}.Cached())
	assert.False(t, colonyfile.Command{Run: "x", Processes: []string{"api"}}.Cached(), "it reads what runs")
	assert.False(t, colonyfile.Command{Run: "x", Devices: []string{"iphone"}}.Cached())
}

func TestContainers(t *testing.T) {
	t.Parallel()
	assert.True(t, load(t, "backend.yaml").Containers())
	mocks := &colonyfile.File{Services: map[string]colonyfile.Service{"sms": {Type: "mock", Routes: "mocks/sms"}}}
	assert.False(t, mocks.Containers(), "Colony answers a mock itself")
}

func TestTargets(t *testing.T) {
	t.Parallel()
	assert.Equal(t, []string{"server"}, load(t, "backend.yaml").Targets())
	mobile := load(t, "mobile.yaml")
	assert.Equal(t, []string{"app-android", "app-ios", "bundle-android", "bundle-ios"}, mobile.Targets())
	bundle, ok := mobile.Target("bundle-ios")
	assert.True(t, ok)
	assert.Equal(t, "node_modules/.cache/colony/bundle-ios", bundle.Output)
	assert.Contains(t, bundle.Run, "expo export:embed --platform ios")
	mobile.Metro.Framework = "react-native"
	bundle, _ = mobile.Target("bundle-android")
	assert.Contains(t, bundle.Run, "react-native bundle --platform android")
	mobile.App.Bundle = nil
	_, ok = mobile.Target("bundle-ios")
	assert.False(t, ok, "no bundle without its section")
	assert.Empty(t, (&colonyfile.File{}).Targets())
}
