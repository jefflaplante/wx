// Plugin side of wx: the tools, the tile and the timer, served through
// the aegis-plugin-sdk. `wx conduit manifest|call|view`.
package wx

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/jefflaplante/aegis-plugin-sdk/pathsreport"
	"github.com/jefflaplante/aegis-plugin-sdk/plugin"
	"github.com/jefflaplante/aegis-plugin-sdk/scene"
	"github.com/jefflaplante/aegis-plugin-sdk/schema"
)

// Version is the plugin version, reported in the manifest. A var so a
// build can bake its own (see the Makefile); the value stays semver.
var Version = "0.1.0"

// Commit and BuildDate are baked by the Makefile; defaults keep
// plain `go build` honest.
var (
	Commit    = "none"
	BuildDate = "unknown"
)

// pluginNow is the clock, replaced in tests.
var pluginNow = time.Now

// server is the plugin as one run serves it.
type server struct {
	ctx       context.Context
	dir       string
	statePath string
	report    *pathsreport.Report
}

// NewPlugin describes wx to the SDK. ctx bounds everything one request
// does.
func NewPlugin(ctx context.Context, dirFlag string) *plugin.Plugin {
	s := &server{ctx: ctx}
	s.dir, s.statePath, s.report = Paths(dirFlag, Version)
	p := &plugin.Plugin{
		Name:        "wx",
		Version:     Version,
		Description: "The home weather tile: conditions and forecast from wttr.in, live ecobee readings, and today's tides.",
		Guide:       pluginGuide,
		Tools:       s.tools(),
		Views:       s.views(),
		Paths:       func() *pathsreport.Report { return s.report },
	}
	return p
}

const pluginGuide = `The home weather tile for Camano Island: current conditions, a 3-day
forecast, the ecobee's live indoor readings — plus a tides tile for the
Weather page.

- wx_status says what the tile shows and when wttr.in was last asked. Read it first.
- wx_fetch refreshes conditions, forecast and tides now. Safe and cheap; needs no approval.
- wx_set_place changes the wttr.in place (default "Camano+Island"). It changes only local state, and fetches right away.
- The tile's ecobee entity and indoor metric bindings are live Home Assistant reads: the client keeps them current on its own, without a fetch.
- Tides come from the Go tides tool, embedded verbatim in their own tile. A missing binary or a failed run omits the tide tile's content and says so in a caption; it never blocks the weather, and one fetch serves both tiles.
- A failed wttr.in fetch falls back to a cached payload up to 2h old; beyond that the tile shows when it last saw data.
- Nothing here is gated: reads, fetches and place changes are all safe.`

// tileViews are the views a fetch changes: the weather tile and the
// tides tile draw from the same fetch.
var tileViews = []string{"weather", "tides"}

// placeRe is what a wttr.in place may look like: Unicode letters and
// digits (Zürich, 東京), spaces, and the punctuation wttr queries use:
// + , . ' -.
var placeRe = regexp.MustCompile(`^[\p{L}\p{N} ,.+'+-]{1,64}$`)

// tools declares the manifest's tools.
func (s *server) tools() []plugin.Tool {
	return []plugin.Tool{
		{
			Name: "status", Description: "Weather state: the place, when wttr.in was last asked, whether tides joined the last draw.", Effect: plugin.Read,
			Run: s.toolStatus,
		},
		{
			Name: "fetch", Description: "Refresh conditions, forecast and tides from wttr.in and the tides tool. Safe and cheap.",
			Input: schema.None(), Effect: plugin.Write, Changes: tileViews,
			Run: s.toolFetch,
		},
		{
			Name: "set_place", Description: "Change the wttr.in place, like \"Camano+Island\" or \"Seattle\". Fetches right away.",
			Input: schema.Object(map[string]any{
				"place": schema.String("The wttr.in place query, like Camano+Island."),
			}), Effect: plugin.Write, Changes: tileViews,
			Run: s.toolSetPlace,
		},
		{
			Name: "tick", Description: "Timer round: refresh when the data is stale. Called by the gateway, not you.",
			Origins: plugin.TimerOnly, Effect: plugin.Write,
			Run: s.toolTick,
		},
	}
}

// views declares the manifest's views.
func (s *server) views() []plugin.View {
	return []plugin.View{
		{Name: "weather", Title: "Weather", Description: "Conditions, forecast and indoor climate.", Span: 1, Column: 1,
			Draw: func(v *plugin.ViewCall) (any, error) { return s.drawTile(), nil }},
		{Name: "tides", Title: "Tides", Description: "Today's tides from the tides tool.", Span: 1, Column: 1,
			Draw: func(v *plugin.ViewCall) (any, error) { return s.drawTides(), nil }},
		{Name: "place_sheet", Title: "Place", Description: "Choose the wttr.in place.", Sheet: true,
			Draw: func(v *plugin.ViewCall) (any, error) { return s.drawPlaceSheet(), nil }},
	}
}

// ---- state refresh

// refresh asks wttr.in and the tides tool, and saves what it saw. A
// failed fetch beyond the cache is stored in the state, not returned:
// the tile draws its last word either way.
func (s *server) refresh(ctx context.Context, st *State) error {
	c := NewClient()
	c.Now = pluginNow
	d, err := c.Fetch(ctx, st.Place)
	if err != nil {
		return err
	}
	st.Data = d
	st.FetchedAt = pluginNow()
	if d.Err != "" {
		st.Err = d.Err
	} else {
		st.Err = ""
	}
	st.History = appendHistory(st.History, d)
	return SaveState(s.statePath, st)
}

// stateForDraw loads the state for a view. The first drawing after an
// install has no cache to draw from: fetch once, so the tile is not
// empty until the timer's first round.
func (s *server) stateForDraw(ctx context.Context) *State {
	st := LoadState(s.statePath)
	if st.FetchedAt.IsZero() {
		_ = s.refresh(ctx, st)
		st = LoadState(s.statePath)
	}
	return st
}

// ---- tools

func (s *server) toolStatus(c *plugin.Call) (*plugin.Result, error) {
	st := LoadState(s.statePath)
	lines := []string{fmt.Sprintf("Weather for %s.", placeLabel(st.Place))}
	if st.FetchedAt.IsZero() {
		lines = append(lines, "wttr.in not fetched yet: fetch, or wait for the timer.")
	} else {
		lines = append(lines, fmt.Sprintf("Fetched %s (%s).", agoText(st.FetchedAt, pluginNow()), stBool(st.Err == "")))
		if d := st.Data; d != nil {
			if d.Err != "" {
				lines = append(lines, "Last fetch: "+d.Err)
			}
			if d.TidesNote != "" {
				lines = append(lines, "Tides tile: "+d.TidesNote)
			} else {
				lines = append(lines, "Tides tile drew the last fetch.")
			}
		}
	}
	return &plugin.Result{OK: true, Content: strings.Join(lines, "\n"), Data: st, Changed: []string{}}, nil
}

func (s *server) toolFetch(c *plugin.Call) (*plugin.Result, error) {
	st := LoadState(s.statePath)
	if err := s.refresh(s.ctx, st); err != nil {
		return nil, err
	}
	st = LoadState(s.statePath)
	lines := []string{}
	if d := st.Data; d != nil {
		if d.Err != "" {
			lines = append(lines, "wttr.in: "+d.Err+" — the tile shows its last word.")
		} else {
			cond := d.Conditions
			lines = append(lines, fmt.Sprintf("%s: %s°F, %s, wind %s mph %s.",
				placeLabel(st.Place), fmt0(cond.TempF), cond.Desc, fmt0(cond.WindMPH), cond.WindDir))
			for i, day := range d.Forecast {
				lines = append(lines, fmt.Sprintf("%s %s: high %d°, low %d°, rain %d%%.",
					ord(i+1), day.Label, day.High, day.Low, day.RainPct))
			}
		}
		if d.TidesNote != "" {
			lines = append(lines, "Tides tile: "+d.TidesNote)
		} else {
			lines = append(lines, "Tides tile embedded.")
		}
	}
	return &plugin.Result{OK: true, Content: strings.Join(lines, "\n"), Data: st, Changed: tileViews}, nil
}

func (s *server) toolSetPlace(c *plugin.Call) (*plugin.Result, error) {
	var in struct {
		Place string `json:"place"`
	}
	if err := c.Decode(&in); err != nil {
		return nil, err
	}
	place := strings.TrimSpace(in.Place)
	if place == "" {
		return nil, &plugin.Refusal{Reason: "Give a place, like Camano+Island."}
	}
	if !placeRe.MatchString(place) {
		return nil, &plugin.Refusal{Reason: fmt.Sprintf("%q is not a wttr.in place (letters, digits, spaces, + , . ' -).", in.Place)}
	}
	st := LoadState(s.statePath)
	st.Place = place
	if err := SaveState(s.statePath, st); err != nil {
		return nil, err
	}
	// Fetch right away, so the next draw shows the new place.
	if err := s.refresh(s.ctx, st); err != nil {
		return nil, err
	}
	st = LoadState(s.statePath)
	content := fmt.Sprintf("Place %s; fetched just now.", placeLabel(place))
	if st.Err != "" {
		content += " Fetch failed: " + st.Err
	}
	return &plugin.Result{OK: true, Content: content, Data: st, Changed: tileViews}, nil
}

// nextTick says when the timer should come back: wttr.in's forecast
// moves hourly and its current block a few times an hour, so half an
// hour between rounds keeps the tile honest without leaning on the
// feed. Never sooner than 60 seconds out.
func (s *server) nextTick(st *State) float64 {
	if st == nil || st.FetchedAt.IsZero() {
		return 0
	}
	const cycle = 1800.0
	age := pluginNow().Sub(st.FetchedAt).Seconds()
	next := cycle - age
	if next < 60 {
		next = 60
	}
	if next > cycle {
		next = cycle
	}
	return next
}

// toolTick is the timer's round: refresh when the data is stale. A
// failed round says so without refusing the rhythm.
func (s *server) toolTick(c *plugin.Call) (*plugin.Result, error) {
	st := LoadState(s.statePath)
	errWord := ""
	if st.FetchedAt.IsZero() || pluginNow().Sub(st.FetchedAt) > 30*time.Minute {
		if err := s.refresh(s.ctx, st); err != nil {
			errWord = err.Error()
		} else {
			st = LoadState(s.statePath)
		}
	}
	res := &plugin.Result{OK: true, Content: "Timer round.", Changed: tileViews, NextTickSeconds: s.nextTick(st)}
	if errWord != "" {
		res.OK = false
		res.Error = errWord
		res.Changed = []string{}
	}
	return res, nil
}

// ---- views

// placeLabel turns a wttr query into a label: "Camano+Island" becomes
// "Camano Island".
func placeLabel(place string) string {
	return strings.ReplaceAll(place, "+", " ")
}

// ord names 1st, 2nd, 3rd for status lines.
func ord(n int) string {
	switch n {
	case 1:
		return "1st"
	case 2:
		return "2nd"
	case 3:
		return "3rd"
	}
	return fmt.Sprintf("%dth", n)
}

// metric builds one metric node the way the pinned tile wrote them.
func metric(label, value, icon, unit string) scene.Node {
	n := scene.Node{"type": "metric", "label": label, "value": value}
	if icon != "" {
		n["icon"] = icon
	}
	if unit != "" {
		n["unit"] = unit
	}
	return n
}

// smallMetric is one grid cell: size s.
func smallMetric(label, value, icon, unit string) scene.Node {
	n := metric(label, value, icon, unit)
	n["size"] = "s"
	return n
}

// drawTile draws the whole pinned scene: hero, details grid, forecast,
// ecobee cluster, tides.
func (s *server) drawTile() scene.Node {
	st := s.stateForDraw(s.ctx)
	kids := []scene.Node{}
	d := st.Data
	if d == nil || (d.Err != "" && d.Conditions.Code == "") {
		note := "No weather yet."
		if st.Err != "" {
			note = "No weather: " + errLine(st.Err)
		}
		return scene.VStack(8, scene.Text(placeLabel(st.Place), "chip"), scene.Note(note))
	}
	cond := d.Conditions

	// Hero: place, temperature, condition icon, feels-like delta.
	icon := wmoIcon(cond.Code, cond.Daylight)
	delta := fmt.Sprintf("Feels %s°, %s", fmt0(cond.FeelsF), cond.Desc)
	hero := metric(placeLabel(st.Place), fmt0(cond.TempF), icon, "°F")
	hero["delta"] = delta
	kids = append(kids, hero)

	// The six small readings, the pinned order.
	kids = append(kids, scene.Grid(2,
		smallMetric("Humidity", fmt0(cond.Humidity), "humidity", "%"),
		smallMetric("Wind", fmt0(cond.WindMPH)+" mph "+cond.WindDir, "wind", ""),
		smallMetric("Barometer", fmt0(cond.Pressure), "cloudy", "hPa"),
		smallMetric("UV index", fmt0(cond.UV), "clear-day", ""),
		smallMetric("Sunrise", cond.Sunrise, "sunrise", ""),
		smallMetric("Sunset", cond.Sunset, "sunset", ""),
	))

	// Forecast: one node, one row per day.
	days := []scene.Node{}
	for _, day := range d.Forecast {
		days = append(days, scene.Node{
			"label": day.Label, "icon": day.Icon,
			"high": fmtInt(day.High) + "°", "low": fmtInt(day.Low) + "°",
			"detail": fmtInt(day.RainPct) + "%",
		})
	}
	if len(days) > 0 {
		kids = append(kids, scene.Node{"type": "forecast", "days": days})
	}

	// The 24-hour temperature spark: the history fetches keep, oldest
	// first. It shows once there is a line to draw — more than one
	// point — and says nothing when the history is thin.
	if vals := sparkValues(st.History); len(vals) > 1 {
		kids = append(kids, scene.Spark(vals, "accent"))
	}

	// Ecobee cluster (pinned 2026-12-09): live thermostat plus indoor
	// readings. Entity and source bindings are live; nothing fetched.
	kids = append(kids, scene.Divider())
	kids = append(kids, scene.Node{"type": "entity", "id": "ecobee", "entity": "climate.my_ecobee", "show": "auto"})
	kids = append(kids, scene.Grid(2,
		scene.Node{"type": "metric", "label": "Indoor humidity", "size": "s", "unit": "%", "source": scene.Node{"entity": "sensor.my_ecobee_humidity"}},
		scene.Node{"type": "metric", "label": "Indoor temp", "size": "s", "unit": "°F", "source": scene.Node{"entity": "sensor.my_ecobee_temperature"}},
	))

	// Provenance: when the feed was last seen, on every draw.
	if !st.FetchedAt.IsZero() {
		kids = append(kids, scene.Caption("wttr.in "+agoText(st.FetchedAt, pluginNow())))
	}
	return scene.VStack(8, kids...)
}

// drawTides draws the tides tile for the Weather page: the tides
// tool's four nodes, verbatim, after a divider. An omitted run says
// why in a caption; the tile draws its last word either way. One fetch
// fills both tiles — this reads the same state the weather tile does.
func (s *server) drawTides() scene.Node {
	st := s.stateForDraw(s.ctx)
	kids := []scene.Node{scene.Divider()}
	d := st.Data
	if d == nil {
		kids = append(kids, scene.Caption("No tides yet: fetch, or wait for the timer."))
		return scene.VStack(8, kids...)
	}
	if d.TidesNote != "" {
		kids = append(kids, scene.Caption(d.TidesNote))
	} else {
		for _, raw := range d.Tides {
			var n scene.Node
			if err := json.Unmarshal(raw, &n); err != nil || n == nil {
				continue
			}
			kids = append(kids, n)
		}
	}
	// Provenance ties the tide figure to the weather fetch that brought it.
	if !st.FetchedAt.IsZero() {
		kids = append(kids, scene.Caption("wttr.in "+agoText(st.FetchedAt, pluginNow())))
	}
	return scene.VStack(8, kids...)
}

// drawPlaceSheet offers the places the tile is switched between.
func (s *server) drawPlaceSheet() scene.Node {
	st := s.stateForDraw(s.ctx)
	kids := []scene.Node{}
	kids = append(kids, scene.Text("Place", "label"), scene.Text(placeLabel(st.Place), "mono"))
	presets := []struct{ label, place string }{
		{"Camano Island — home", "Camano+Island"},
		{"Stanwood — the shops", "Stanwood"},
		{"Seattle — the city", "Seattle"},
	}
	var btns []scene.Node
	for _, p := range presets {
		btns = append(btns, scene.Button("place-"+slug(p.place), p.label, "set_place", map[string]any{"place": p.place}))
	}
	kids = append(kids, scene.VStack(6, btns...))
	return scene.VStack(8, kids...)
}

// RunPlugin is `wx conduit <verb> [name]`: it writes the one JSON
// document and returns an error only for a protocol failure. It always
// resolves the directory the same way as the command line: --dir is not
// passed on the protocol path, so $WX_DIR and the default decide.
func RunPlugin(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	return NewPlugin(ctx, "").Main(args, stdin, stdout)
}
