// Package wx — state store: where wx keeps its files, the state the
// tile draws from, and small formatting helpers.
package wx

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jefflaplante/aegis-plugin-sdk/lock"
	"github.com/jefflaplante/aegis-plugin-sdk/pathsreport"
)

// Paths resolves the state directory in the datadir order: --dir, then
// $WX_DIR, then the default ~/.local/share/wx. It reports the files for
// the paths tool and creates nothing.
func Paths(dirFlagArg, version string) (dir string, statePath string, report *pathsreport.Report) {
	r := pathsreport.New("wx", version)
	dir = dirFlagArg
	source := "--dir"
	if dir == "" && os.Getenv("WX_DIR") != "" {
		dir = os.Getenv("WX_DIR")
		source = "$WX_DIR"
	}
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", "", r
		}
		dir = filepath.Join(home, ".local", "share", "wx")
		source = "default (no $WX_DIR)"
	}
	statePath = filepath.Join(dir, "state.json")
	st := pathsreport.Stat("state", statePath, source)
	r.Add("state file", st.Path, st.Source)
	r.AddEnv("WX_DIR")
	r.Note("wx keeps one state file whoever runs it; the tile draws from it without asking wttr.in.")
	return dir, statePath, r
}

// DefaultPlace is the wttr.in query for home.
const DefaultPlace = "Camano+Island"

// Conditions is the current block the tile's hero and grid draw from.
type Conditions struct {
	TempF    float64 `json:"temp_f"`
	FeelsF   float64 `json:"feels_f"`
	Desc     string  `json:"desc"`
	Code     string  `json:"code"`
	Humidity float64 `json:"humidity"`
	WindMPH  float64 `json:"wind_mph"`
	WindDir  string  `json:"wind_dir"`
	Pressure float64 `json:"pressure"`
	UV       float64 `json:"uv"`
	Sunrise  string  `json:"sunrise"`
	Sunset   string  `json:"sunset"`
	Daylight bool    `json:"daylight"`
}

// Day is one forecast row.
type Day struct {
	Label   string `json:"label"`
	Icon    string `json:"icon"`
	High    int    `json:"high"`
	Low     int    `json:"low"`
	RainPct int    `json:"rain_pct"`
}

// Data is one fetch's worth: what wttr said and what the tides tool
// printed, plus when and how it went.
type Data struct {
	Place      string            `json:"place"`
	Conditions Conditions        `json:"conditions"`
	Forecast   []Day             `json:"forecast,omitempty"`
	Tides      []json.RawMessage `json:"tides,omitempty"`
	TidesNote  string            `json:"tides_note,omitempty"`
	FetchedAt  time.Time         `json:"fetched_at"`
	Err        string            `json:"err,omitempty"`
}

// State is what the tile draws from: the place, the last fetch and its
// data, and a small history of temperatures for the spark.
type State struct {
	Place     string         `json:"place"`
	Data      *Data          `json:"data,omitempty"`
	History   []HistoryPoint `json:"history,omitempty"`
	FetchedAt time.Time      `json:"fetched_at"`
	Err       string         `json:"err,omitempty"`
}

// HistoryPoint is one temperature reading kept for the spark.
type HistoryPoint struct {
	At    time.Time `json:"at"`
	TempF float64   `json:"temp_f"`
}

// LoadState reads the state file; none yet is an empty state at the
// default place.
func LoadState(statePath string) *State {
	st := &State{Place: DefaultPlace}
	data, err := os.ReadFile(statePath)
	if err != nil {
		return st
	}
	var got State
	if err := json.Unmarshal(data, &got); err != nil {
		return st
	}
	if got.Place != "" {
		st.Place = got.Place
	}
	st.Data = got.Data
	st.History = got.History
	st.FetchedAt = got.FetchedAt
	st.Err = got.Err
	migrateState(st, data)
	return st
}

// migrateState upgrades a state written before the JSON tags. The old
// file's camelCase keys decode only partially: encoding/json also
// matches case-insensitively, so single-word keys (Code, Err,
// Forecast) still land while the multi-word ones (TempF, WindMPH,
// FetchedAt) are lost — the tile would draw a 0° temperature beside a
// live description. A data block carrying a key only the old writer
// emitted marks the old format: the fetch is dropped and FetchedAt
// cleared, so the next draw or tick refetches. The place and History
// carried tags from the start and survive.
func migrateState(st *State, raw []byte) {
	var probe struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if json.Unmarshal(raw, &probe) != nil || probe.Data == nil {
		return
	}
	for _, key := range []string{"FetchedAt", "TidesNote"} {
		if _, old := probe.Data[key]; old {
			st.Data = nil
			st.FetchedAt = time.Time{}
			return
		}
	}
}

// SaveState writes the state file atomically under the directory lock,
// so a view never reads a half-written file while a write call runs.
func SaveState(statePath string, st *State) error {
	dir := filepath.Dir(statePath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	unlock, err := lock.Acquire(filepath.Join(dir, ".lock"), 5*time.Second)
	if err != nil {
		return fmt.Errorf("state lock: %w", err)
	}
	defer unlock()
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := statePath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, statePath)
}

// pruneHistory keeps the temperature spark to a day of half-hour
// spacing, one point per fetch.
func pruneHistory(h []HistoryPoint) []HistoryPoint {
	if len(h) > 48 {
		h = h[len(h)-48:]
	}
	return h
}

// appendHistory adds a point when the fetch reported a temperature.
func appendHistory(h []HistoryPoint, d *Data) []HistoryPoint {
	if d == nil || d.Err != "" {
		return h
	}
	return pruneHistory(append(h, HistoryPoint{At: d.FetchedAt, TempF: d.Conditions.TempF}))
}

// sparkValues is the history's temperatures, oldest first, for the
// tile's spark.
func sparkValues(h []HistoryPoint) []float64 {
	vals := make([]float64, 0, len(h))
	for _, p := range h {
		vals = append(vals, p.TempF)
	}
	return vals
}

// fmt0 formats a whole number or a dash.
func fmt0(v float64) string {
	return strconv.FormatFloat(v, 'f', 0, 64)
}

// fmtInt formats an int.
func fmtInt(v int) string {
	return strconv.Itoa(v)
}

// agoText says how long ago t was, for captions and status lines.
func agoText(t, now time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := now.Sub(t)
	switch {
	case d < 0:
		return "just now"
	case d < 90*time.Second:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh%02dm ago", int(d.Hours()), int(d.Minutes())%60)
	default:
		return t.Format("Jan 2 15:04")
	}
}

// stBool is a tiny helper for status lines.
func stBool(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// slug makes a node id out of a string.
func slug(s string) string {
	s = strings.ToLower(s)
	s = strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			return r
		}
		return '-'
	}, s)
	if len(s) > 40 {
		s = s[:40]
	}
	return s
}
