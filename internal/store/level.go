package store

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Level is the raw integer stored in logs.level.
//
// The robo.db schema has no lookup table for it, so the mapping below is
// derived from the log payloads themselves:
//
//	1 "waiting for a ball", "status: position ... mode PASSIVE"  -> informational
//	2 "height map and odometry seem to use different frames, routes will be wrong" -> warning
//	3 "face detection failed: ...", "error in standup"            -> error
//
// If your firmware uses a different enum, override it at startup with
// -levels '{"0":"debug","1":"info",...}' or LEVELS='{}'; nothing else in the
// code base depends on the names.
type Level int

// Names of the levels we know how to label. Unknown numbers fall back to
// "level-<n>" so that new log levels never disappear from the dashboard.
type LevelMap map[int]string

// DefaultLevelMap is the mapping described above. Level 0 and level 4 are not
// present in robo.db but are pre-declared so that TRACE/FATAL messages from a
// future build are still labelled correctly.
func DefaultLevelMap() LevelMap {
	return LevelMap{
		0: "debug",
		1: "info",
		2: "warn",
		3: "error",
		4: "fatal",
	}
}

// ParseLevelMap decodes a JSON object of {"3": "error"} or {"3": "error"}.
func ParseLevelMap(raw string) (LevelMap, error) {
	if strings.TrimSpace(raw) == "" {
		return DefaultLevelMap(), nil
	}
	var out LevelMap
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		var asInt map[int]string
		if err2 := json.Unmarshal([]byte(raw), &asInt); err2 != nil {
			return nil, fmt.Errorf("levels: expected JSON object {\"3\":\"error\"}: %w", err)
		}
		out = asInt
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("levels: empty mapping")
	}
	return out, nil
}

// Name returns the display name for a raw level value.
func (m LevelMap) Name(l int) string {
	if n, ok := m[l]; ok {
		return n
	}
	return "level-" + strconv.Itoa(l)
}

// Severity orders levels for stacking and sorting: debug < info < warn < error < fatal.
// Unknown levels keep their numeric order after the known ones.
func (m LevelMap) Severity(l int) int {
	switch m.Name(l) {
	case "trace", "debug":
		return 10
	case "info":
		return 20
	case "notice":
		return 25
	case "warn", "warning":
		return 30
	case "error":
		return 40
	case "fatal", "critical":
		return 50
	}
	return 60 + l
}

// Order returns the level values sorted by severity, given the set present in the data.
func (m LevelMap) Order(present []int) []int {
	out := append([]int(nil), present...)
	sort.SliceStable(out, func(i, j int) bool {
		si, sj := m.Severity(out[i]), m.Severity(out[j])
		if si != sj {
			return si < sj
		}
		return out[i] < out[j]
	})
	return out
}

// ErrorLevels returns the level values that should count as "bad" for the
// error-rate KPI: everything at warning severity or above.
func (m LevelMap) ErrorLevels(present []int) []int {
	out := []int{} // never nil: JSON must be [] not null
	for _, l := range present {
		if m.Severity(l) >= 30 {
			out = append(out, l)
		}
	}
	return out
}
