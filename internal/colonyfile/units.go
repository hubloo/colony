package colonyfile

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Memory is an amount of memory in bytes, written as 600m, 1g or 1.5g.
type Memory int64

var memoryPattern = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)([mg])$`)

// ParseMemory reads an amount of memory.
func ParseMemory(s string) (Memory, error) {
	m := memoryPattern.FindStringSubmatch(strings.ToLower(strings.TrimSpace(s)))
	if m == nil {
		return 0, fmt.Errorf("memory %q: write it as 600m or 1.5g", s)
	}
	n, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, fmt.Errorf("memory %q: %w", s, err)
	}
	unit := float64(1 << 20)
	if m[2] == "g" {
		unit = 1 << 30
	}
	return Memory(n * unit), nil
}

// UnmarshalYAML reads an amount written as 600m or 1.5g.
func (m *Memory) UnmarshalYAML(unmarshal func(any) error) error {
	var s string
	if err := unmarshal(&s); err != nil {
		return err
	}
	parsed, err := ParseMemory(s)
	if err != nil {
		return err
	}
	*m = parsed
	return nil
}

// MarshalYAML writes the amount the way a file writes it.
func (m Memory) MarshalYAML() (any, error) { return m.String(), nil }

// String writes the amount as a file writes it, to a tenth of a gigabyte above one.
func (m Memory) String() string {
	if m%(1<<30) == 0 {
		return strconv.FormatInt(int64(m)>>30, 10) + "g"
	}
	if m >= 1<<30 {
		return strconv.FormatFloat(float64(m)/(1<<30), 'f', 1, 64) + "g"
	}
	return strconv.FormatInt(int64(m)>>20, 10) + "m"
}

// Duration is a duration written as 10m or 90s.
type Duration time.Duration

// UnmarshalYAML reads a duration written as 10m or 90s.
func (d *Duration) UnmarshalYAML(unmarshal func(any) error) error {
	var s string
	if err := unmarshal(&s); err != nil {
		return err
	}
	parsed, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("duration %q: write it as 10m or 90s", s)
	}
	*d = Duration(parsed)
	return nil
}
