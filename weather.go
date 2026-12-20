// Package wx gathers the home weather tile's data and draws its scene:
// current conditions and forecast from wttr.in, indoor climate through
// live Home Assistant bindings, and today's tides from the tides tool.
//
// Sources:
//
//   - wttr.in j1 (free, no key): current conditions, astronomy and a
//     3-day forecast. A failed fetch falls back to a cached payload up
//     to 2h old; beyond that, the tile says when it last saw data.
//   - Home Assistant entity bindings (entity node and metric source):
//     drawn into the scene, kept current by the client and the gateway
//     on their own; this plugin never fetches them.
//   - the Go tides tool (`tides patch --date <today PT>`, no tide math
//     here): four nodes — chart, extremes, provenance, link — embedded
//     verbatim. A missing binary, a nonzero exit or bad JSON omits the
//     tide section; it never blocks the weather.
package wx

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Base URL and tides path, overridden in tests. NewClient consults the
// environment once, so the plugintest gateway can point the plugin at
// httptest fakes with WX_WTTR_BASE and WX_TIDES_BIN.
var (
	wttrBase = "https://wttr.in/"
	tidesBin = "" // resolved in NewClient; never empty there
)

func overrideFromEnv() {
	if v := os.Getenv("WX_WTTR_BASE"); v != "" {
		wttrBase = v
	}
	if v := os.Getenv("WX_TIDES_BIN"); v != "" {
		tidesBin = v
	}
}

// defaultTides is the tides tool's installed path.
func defaultTides() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "ocgo", "bin", "tides")
}

// Client fetches weather data.
type Client struct {
	HTTP     *http.Client
	Now      func() time.Time
	Tides    string // path of the tides binary
	CacheDir string
}

// NewClient is a client with the default clock and HTTP settings.
func NewClient() *Client {
	overrideFromEnv()
	cache := os.Getenv("WX_CACHE_DIR")
	if cache == "" {
		home, err := os.UserHomeDir()
		if err == nil {
			cache = filepath.Join(home, ".cache", "jules")
		} else {
			cache = filepath.Join(os.TempDir(), "wx-cache")
		}
	}
	tides := tidesBin
	if tides == "" {
		tides = defaultTides()
	}
	return &Client{HTTP: &http.Client{Timeout: 20 * time.Second}, Now: time.Now, Tides: tides, CacheDir: cache}
}

// j1 is the slice of the wttr.in j1 document this plugin reads. Field
// names are wttr's; anything unread stays unread.
type j1 struct {
	CurrentCondition []struct {
		TempF          string `json:"temp_F"`
		FeelsLikeF     string `json:"FeelsLikeF"`
		Humidity       string `json:"humidity"`
		WindspeedMiles string `json:"windspeedMiles"`
		Winddir16Point string `json:"winddir16Point"`
		Pressure       string `json:"pressure"`
		UVIndex        string `json:"uvIndex"`
		WeatherCode    string `json:"weatherCode"`
		WeatherDesc    []struct {
			Value string `json:"value"`
		} `json:"weatherDesc"`
	} `json:"current_condition"`
	Weather []j1Day `json:"weather"`
}

type j1Day struct {
	Date      string `json:"date"`
	MaxtempF  string `json:"maxtempF"`
	MintempF  string `json:"mintempF"`
	Astronomy []struct {
		Sunrise string `json:"sunrise"`
		Sunset  string `json:"sunset"`
	} `json:"astronomy"`
	Hourly []struct {
		Time         string `json:"time"`
		WeatherCode  string `json:"weatherCode"`
		ChanceofRain string `json:"chanceofrain"`
	} `json:"hourly"`
}

// tidePatch is what `tides patch` prints: one children object of four
// named nodes, embedded verbatim into the scene.
type tidePatch struct {
	Children map[string]json.RawMessage `json:"children"`
}

// tideOrder is the order the tide nodes go in the scene, matching the
// Python tile this replaces.
var tideOrder = []string{"tide-chart", "tide-extremes", "tide-provenance", "tide-link"}

// Fetch reads wttr.in (cache on failure) and today's tides (optional),
// and returns what the tile draws from. wttr being down beyond the
// cache is a stored error, not a refusal: the tile draws its last word.
func (c *Client) Fetch(ctx context.Context, place string) (*Data, error) {
	d := &Data{Place: place}
	doc, _, err := c.fetchJ1(ctx, place)
	if err != nil {
		d.Err = err.Error()
	} else {
		d.Conditions = conditions(doc)
		d.Forecast = forecast(doc)
	}
	nodes, note := c.tides(ctx, c.Now())
	d.Tides = nodes
	d.TidesNote = note
	d.FetchedAt = c.Now()
	return d, nil
}

// fetchJ1 fetches the j1 document, falling back to the cached payload
// up to 2h old.
func (c *Client) fetchJ1(ctx context.Context, place string) (*j1, time.Time, error) {
	u := wttrBase + url.PathEscape(place) + "?format=j1"
	cache := filepath.Join(c.CacheDir, "wttr-j1-"+place+".json")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, time.Time{}, err
	}
	// wttr.in serves plain JSON to curl-like agents.
	req.Header.Set("User-Agent", "curl/8.5.0")
	var fetchErr error
	res, err := c.HTTP.Do(req)
	if err != nil {
		fetchErr = fmt.Errorf("wttr.in unreachable: %w", err)
	} else {
		defer res.Body.Close()
		switch {
		case res.StatusCode != http.StatusOK:
			fetchErr = fmt.Errorf("wttr.in said %s", res.Status)
		default:
			body, rerr := io.ReadAll(io.LimitReader(res.Body, 4<<20))
			switch {
			case rerr != nil:
				fetchErr = rerr
			default:
				var doc j1
				if jerr := json.Unmarshal(body, &doc); jerr != nil {
					fetchErr = fmt.Errorf("bad j1 document: %w", jerr)
				} else if len(doc.CurrentCondition) == 0 {
					fetchErr = fmt.Errorf("j1 document has no current_condition")
				} else {
					_ = os.MkdirAll(c.CacheDir, 0o755)
					_ = os.WriteFile(cache, body, 0o644)
					pruneCache(c.CacheDir, c.Now())
					return &doc, c.Now(), nil
				}
			}
		}
	}
	// Fetch failed: the cache, if fresh enough, still serves.
	if st, serr := os.Stat(cache); serr == nil && c.Now().Sub(st.ModTime()) <= 2*time.Hour {
		if data, rerr := os.ReadFile(cache); rerr == nil {
			var doc j1
			if jerr := json.Unmarshal(data, &doc); jerr == nil && len(doc.CurrentCondition) > 0 {
				return &doc, st.ModTime(), nil
			}
		}
	}
	return nil, time.Time{}, fetchErr
}

// cacheTTL is how long a wttr payload file is kept. The fallback only
// reads one up to 2h old, so anything older than two days is dead
// weight; a successful fetch sweeps it.
const cacheTTL = 48 * time.Hour

// pruneCache removes this client's wttr cache files older than the
// TTL — old places, stray names. Best effort, like the cache writes.
func pruneCache(dir string, now time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "wttr-j1") || !strings.HasSuffix(name, ".json") {
			continue
		}
		info, ierr := e.Info()
		if ierr != nil || now.Sub(info.ModTime()) <= cacheTTL {
			continue
		}
		_ = os.Remove(filepath.Join(dir, name))
	}
}

// tides runs the tides binary for today in Pacific time and decodes its
// patch document. A missing binary, nonzero exit or bad JSON is a note
// (omitted section), never a failure: weather outranks tides.
func (c *Client) tides(ctx context.Context, now time.Time) ([]json.RawMessage, string) {
	if c.Tides == "" {
		return nil, "tides binary missing; tide section omitted"
	}
	if _, err := os.Stat(c.Tides); err != nil {
		return nil, "tides binary missing; tide section omitted"
	}
	pt, perr := loadPT()
	if perr != nil {
		return nil, "no Pacific zone on this machine; tide section omitted"
	}
	day := now.In(pt).Format("2006-01-02")
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// --date keeps the run reproducible; the tool's default is its own
	// today, which may differ around midnight.
	out, err := runCommand(cctx, []string{c.Tides, "patch", "--date", day})
	if err != nil {
		return nil, "tides failed (" + errLine(err.Error()) + "); tide section omitted"
	}
	var doc tidePatch
	if jerr := json.Unmarshal(out, &doc); jerr != nil {
		return nil, "tides printed bad JSON; tide section omitted"
	}
	nodes := make([]json.RawMessage, 0, len(tideOrder))
	for _, k := range tideOrder {
		raw, ok := doc.Children[k]
		if !ok {
			return nil, "tides patch missed " + k + "; tide section omitted"
		}
		nodes = append(nodes, raw)
	}
	return nodes, ""
}

// loadPT reads the Pacific zone; replaced in tests.
var loadPT = func() (*time.Location, error) {
	return time.LoadLocation("America/Los_Angeles")
}

// runCommand runs one command to completion and returns its stdout;
// replaced in tests.
var runCommand = func(ctx context.Context, cmd []string) ([]byte, error) {
	out, err := exec.CommandContext(ctx, cmd[0], cmd[1:]...).Output()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok && len(ee.Stderr) > 0 {
			return out, fmt.Errorf("%s: %s", err, strings.TrimSpace(string(ee.Stderr)))
		}
		return out, err
	}
	return out, nil
}

// conditions converts the j1 current block to the tile's figures.
func conditions(doc *j1) Conditions {
	cur := doc.CurrentCondition[0]
	c := Conditions{
		TempF:    fnum(cur.TempF),
		FeelsF:   fnum(cur.FeelsLikeF),
		Desc:     descOf(cur.WeatherDesc),
		Code:     strings.TrimSpace(cur.WeatherCode),
		Humidity: fnum(cur.Humidity),
		WindMPH:  fnum(cur.WindspeedMiles),
		WindDir:  strings.TrimSpace(cur.Winddir16Point),
		Pressure: fnum(cur.Pressure),
		UV:       fnum(cur.UVIndex),
	}
	if len(doc.Weather) > 0 && len(doc.Weather[0].Astronomy) > 0 {
		a := doc.Weather[0].Astronomy[0]
		c.Sunrise = compactClock(a.Sunrise)
		c.Sunset = compactClock(a.Sunset)
		c.Daylight = isDay(a.Sunrise, a.Sunset, time.Now())
	}
	return c
}

// forecast converts the j1 days to the tile's forecast rows.
func forecast(doc *j1) []Day {
	days := make([]Day, 0, len(doc.Weather))
	for _, w := range doc.Weather {
		hi := round(fnum(w.MaxtempF))
		lo := round(fnum(w.MintempF))
		rain := 0
		for _, h := range w.Hourly {
			if p := int(fnum(h.ChanceofRain)); p > rain {
				rain = p
			}
		}
		// The Python tile took the noon-ish slot's code; hourly times
		// are HHMM without a colon, so "1200" is noon. The fifth slot
		// (every 3h) is the fallback it used.
		iconCode := ""
		for _, h := range w.Hourly {
			if h.Time == "1200" {
				iconCode = h.WeatherCode
				break
			}
		}
		if iconCode == "" && len(w.Hourly) > 4 {
			iconCode = w.Hourly[4].WeatherCode
		}
		days = append(days, Day{
			Label:   dayLabel(w.Date),
			Icon:    wmoIcon(iconCode, true),
			High:    hi,
			Low:     lo,
			RainPct: rain,
		})
	}
	return days
}

// descOf is the condition sentence, lower-cased as the tile showed it.
func descOf(d []struct {
	Value string `json:"value"`
}) string {
	if len(d) == 0 {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(d[0].Value))
}

// isDay says whether now falls between sunrise and sunset ("07:49 AM").
// Without both times it falls back to 7-19h, as the Python tile did.
func isDay(rise, sets string, now time.Time) bool {
	r, e1 := parseClock(rise)
	s, e2 := parseClock(sets)
	if e1 != nil || e2 != nil {
		h := now.Hour()
		return h >= 7 && h < 19
	}
	return !now.Before(r) && !now.After(s)
}

// parseClock reads "07:49 AM".
func parseClock(s string) (time.Time, error) {
	return time.Parse("03:04 PM", strings.TrimSpace(s))
}

// compactClock renders "07:49 AM" as "7:49 AM"; an unreadable string
// goes back as it came.
func compactClock(s string) string {
	t, err := parseClock(s)
	if err != nil {
		return strings.TrimSpace(s)
	}
	return t.Format("3:04 PM")
}

// dayLabel makes "Mon" out of a j1 date (2006-01-02).
func dayLabel(date string) string {
	t, err := time.Parse("2006-01-02", date)
	if err != nil {
		return date
	}
	return t.Format("Mon")
}

// wmoIcon maps a wttr.in 3-digit code (the weather.com legacy catalog,
// NOT the 0-99 WMO table) to a canvas icon name, day or night. Unknown
// codes are cloudy, as in the Python tile.
func wmoIcon(code string, day bool) string {
	switch code {
	case "113":
		if day {
			return "clear-day"
		}
		return "clear-night"
	case "116":
		if day {
			return "partly-cloudy-day"
		}
		return "partly-cloudy-night"
	case "119", "122":
		return "cloudy"
	case "143", "248", "260":
		return "fog"
	case "176", "263", "266", "293", "296":
		return "drizzle"
	case "299", "302", "305":
		return "rain"
	case "308", "320", "350":
		return "heavy-rain"
	case "179", "182", "185", "227", "230", "246", "323", "326", "329",
		"332", "335", "338", "368", "371", "374", "377", "392", "395":
		return "snow"
	case "200", "386", "389":
		return "thunderstorm"
	}
	return "cloudy"
}

// fnum reads a wttr number string as a float; unreadable is 0.
func fnum(s string) float64 {
	f, _ := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return f
}

// round rounds half away from zero, as Python's round showed on these
// figures in practice.
func round(f float64) int {
	if f < 0 {
		return -int(-f + 0.5)
	}
	return int(f + 0.5)
}

// errLine is the one-line reason a command failed, trimmed for a note.
func errLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 120 {
		s = s[:117] + "…"
	}
	return s
}
