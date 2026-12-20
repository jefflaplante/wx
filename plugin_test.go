package wx

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"

	"testing"
	"time"

	"context"
	"github.com/jefflaplante/aegis-plugin-sdk/plugintest"

	"github.com/jefflaplante/aegis-plugin-sdk/protocol"
)

// fakeWTTR stands in for wttr.in: one j1 document with figures chosen
// to exercise the conversions (temp kept as-is, clock reformatting,
// noon icon slot, hourly rain chances).
func fakeWTTR(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/Camano+Island" && r.URL.Path != "/Camano%20Island" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("User-Agent") == "" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{
		  "current_condition": [{
		    "temp_F": "39", "FeelsLikeF": "35", "humidity": "94",
		    "windspeedMiles": "2", "winddir16Point": "SSE", "pressure": "1014",
		    "uvIndex": "0", "weatherCode": "176",
		    "weatherDesc": [{"value": "Patchy rain nearby"}]
		  }],
		  "weather": [
		    {"date": "2026-12-19", "maxtempF": "42.4", "mintempF": "36.6",
		     "astronomy": [{"sunrise": "07:57 AM", "sunset": "04:18 PM"}],
		     "hourly": [
		       {"time": "900", "weatherCode": "116", "chanceofrain": "60"},
		       {"time": "1200", "weatherCode": "119", "chanceofrain": "79"},
		       {"time": "1500", "weatherCode": "176", "chanceofrain": "45"}
		     ]},
		    {"date": "2026-12-20", "maxtempF": "39.2", "mintempF": "35.8",
		     "astronomy": [{"sunrise": "07:58 AM", "sunset": "04:18 PM"}],
		     "hourly": [
		       {"time": "1200", "weatherCode": "122", "chanceofrain": "74"}
		     ]},
		    {"date": "2026-12-21", "maxtempF": "39.0", "mintempF": "31.2",
		     "astronomy": [{"sunrise": "07:59 AM", "sunset": "04:19 PM"}],
		     "hourly": [
		       {"time": "1200", "weatherCode": "323", "chanceofrain": "27"}
		     ]}
		  ]
		}`)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// fakeTides writes a tides binary that prints a patch document, so the
// plugin's exec path is exercised without the real tool.
func fakeTides(t *testing.T, payload string) string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "tides")
	script := "#!/bin/sh\nexec cat <<'EOF'\n" + payload + "\nEOF\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

const goodTides = `{"children": {
  "tide-chart": {"type": "html", "id": "tide-chart", "value": "<div>curve</div>"},
  "tide-extremes": {"type": "text", "id": "tide-extremes", "value": "High 1:03 AM 8.1 ft"},
  "tide-provenance": {"type": "text", "id": "tide-provenance", "value": "modeled"},
  "tide-link": {"type": "link", "id": "tide-link", "label": "NOAA", "href": "https://example.invalid/tides"}
}}`

// testEnv points the plugin at fakes and a private state directory, and
// builds the binary the way the gateway runs it. The gateway child gets
// the variables through the entry's env; the in-process plugin reads
// them from the test process, which t.Setenv sets.
func testEnv(t *testing.T) (*plugintest.Gateway, string) {
	t.Helper()
	wttr := fakeWTTR(t)
	tides := fakeTides(t, goodTides)
	dir := t.TempDir()
	cache := t.TempDir()
	t.Setenv("WX_DIR", dir)
	t.Setenv("WX_WTTR_BASE", wttr+"/")
	t.Setenv("WX_TIDES_BIN", tides)
	t.Setenv("WX_CACHE_DIR", cache)
	// A Pacific zone is assumed present; if this machine lacks tzdata,
	// the tides note asserts the degraded path instead.
	bin := plugintest.Build(t, "./cmd/wx")
	g := &plugintest.Gateway{
		Path: bin,
		Name: "wx",
		Env: map[string]string{
			"WX_DIR":       dir,
			"WX_WTTR_BASE": wttr + "/",
			"WX_TIDES_BIN": tides,
			"WX_CACHE_DIR": cache,
		},
	}
	return g, dir
}

func TestManifestChecks(t *testing.T) {
	g, _ := testEnv(t)
	m, err := g.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != "wx" || m.Protocol != protocol.Version {
		t.Errorf("manifest name %q protocol %d", m.Name, m.Protocol)
	}
	if len(m.Tools) == 0 || len(m.Views) == 0 {
		t.Errorf("manifest has %d tools %d views", len(m.Tools), len(m.Views))
	}
}

func TestFetchStatusSetPlace(t *testing.T) {
	g, dir := testEnv(t)

	// Fetch with no state yet: all tools answer, the state file lands.
	res, err := g.Agent("fetch", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK {
		t.Fatalf("fetch said: %s", res.Error)
	}
	if _, err := os.Stat(filepath.Join(dir, "state.json")); err != nil {
		t.Fatalf("no state file: %v", err)
	}

	res, err = g.Agent("status", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK {
		t.Fatalf("status said: %s", res.Error)
	}

	// The figures the tile draws, converted the way the Python tile
	// showed them: temp 39, rain max 79%, noon icon cloudy (119).
	var st State
	raw, _ := json.Marshal(res.Data)
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	if st.Data == nil || st.Data.Err != "" {
		t.Fatalf("fetch data %v err %q", st.Data, st.Err)
	}
	if got := st.Data.Conditions.TempF; got != 39 {
		t.Errorf("temp %v, want 39", got)
	}
	if st.Data.Conditions.Sunrise != "7:57 AM" {
		t.Errorf("sunrise %q, want 7:57 AM", st.Data.Conditions.Sunrise)
	}
	if len(st.Data.Forecast) != 3 {
		t.Fatalf("forecast %d days, want 3", len(st.Data.Forecast))
	}
	if st.Data.Forecast[0].RainPct != 79 {
		t.Errorf("1st day rain %d, want 79", st.Data.Forecast[0].RainPct)
	}
	if st.Data.Forecast[0].Icon != "cloudy" {
		t.Errorf("1st day icon %q, want cloudy (noon code 119)", st.Data.Forecast[0].Icon)
	}
	if st.Data.Forecast[2].Icon != "snow" {
		t.Errorf("3rd day icon %q, want snow (code 323)", st.Data.Forecast[2].Icon)
	}
	if st.Data.Forecast[2].High != 39 || st.Data.Forecast[2].Low != 31 {
		t.Errorf("3rd day hi/lo %d/%d, want 39/31", st.Data.Forecast[2].High, st.Data.Forecast[2].Low)
	}
	if len(st.Data.Tides) != 4 || st.Data.TidesNote != "" {
		t.Errorf("tides %d nodes note %q, want 4 and empty", len(st.Data.Tides), st.Data.TidesNote)
	}

	// set_place with the same place: exercises the write path without
	// moving anything.
	res, err = g.Agent("set_place", map[string]any{"place": "Camano+Island"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK {
		t.Fatalf("set_place said: %s", res.Error)
	}
	// A bad place is refused.
	res, err = g.Agent("set_place", map[string]any{"place": "Se@ttle; rm -rf"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if res.OK || res.Error == "" {
		t.Errorf("bad place answered ok %v error %q", res.OK, res.Error)
	}

	// The timer answers and stays in its cycle.
	res, err = g.Tick("tick")
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK {
		t.Fatalf("tick said: %s", res.Error)
	}
	if res.NextTickSeconds <= 0 || res.NextTickSeconds > 1800 {
		t.Errorf("next tick %v, want within the half-hour cycle", res.NextTickSeconds)
	}
}

func TestTileDrawsAndStays(t *testing.T) {
	g, _ := testEnv(t)
	if _, err := g.Agent("fetch", nil, true); err != nil {
		t.Fatal(err)
	}
	// Every view draws for every gateway profile, sheet included.
	p := NewPlugin(context.Background(), os.Getenv("WX_DIR"))
	plugintest.CheckPlugin(t, p)
	// Two draws of one state are identical, so the gateway does not
	// refetch anything between redraws.
	first := plugintest.Draw(t, p, "weather", nil, plugintest.Gateways["rich"]...)
	second := plugintest.Draw(t, p, "weather", nil, plugintest.Gateways["rich"]...)
	b1, _ := json.Marshal(first.Root)
	b2, _ := json.Marshal(second.Root)
	if string(b1) != string(b2) {
		t.Errorf("the tile scene changed between draws of one state:\n%s\n%s", b1, b2)
	}
	// The pinned structure is present: hero, six-grid, forecast,
	// ecobee entity, indoor grid. Tides moved to their own tile.
	s := string(b1)
	for _, want := range []string{
		"Camano Island", "Feels 35°", "Humidity", "Wind", "Barometer",
		"UV index", "Sunrise", "Sunset", "forecast", "climate.my_ecobee",
		"sensor.my_ecobee_temperature",
	} {
		if !contains(s, want) {
			t.Errorf("tile scene misses %q", want)
		}
	}
	for _, gone := range []string{"tide-chart", "tide-link"} {
		if contains(s, gone) {
			t.Errorf("tile scene still carries %q; tides moved to their own tile", gone)
		}
	}

	// The tides tile draws the tides tool's nodes from the same state.
	tb1, _ := json.Marshal(plugintest.Draw(t, p, "tides", nil, plugintest.Gateways["rich"]...).Root)
	ts := string(tb1)
	for _, want := range []string{"tide-chart", "tide-extremes", "tide-provenance", "tide-link"} {
		if !contains(ts, want) {
			t.Errorf("tides tile scene misses %q", want)
		}
	}
	if contains(ts, "tide section omitted") {
		t.Errorf("tides tile says omitted despite a good tides run: %s", ts)
	}
}

func TestTileCarriesTheTemperatureSpark(t *testing.T) {
	g, dir := testEnv(t)
	if _, err := g.Agent("fetch", nil, true); err != nil {
		t.Fatal(err)
	}
	p := NewPlugin(context.Background(), dir)

	// One fetch, one history point: no spark yet, no one-dot line.
	scene1, _ := json.Marshal(plugintest.Draw(t, p, "weather", nil, plugintest.Gateways["rich"]...).Root)
	if contains(string(scene1), `"type":"spark"`) {
		t.Errorf("one history point should draw no spark: %s", scene1)
	}

	// Three points make the spark, oldest first.
	st := LoadState(filepath.Join(dir, "state.json"))
	st.History = []HistoryPoint{
		{At: time.Now().Add(-2 * time.Hour), TempF: 40},
		{At: time.Now().Add(-1 * time.Hour), TempF: 42},
		{At: time.Now(), TempF: 41},
	}
	if err := SaveState(filepath.Join(dir, "state.json"), st); err != nil {
		t.Fatal(err)
	}
	scene2, _ := json.Marshal(plugintest.Draw(t, p, "weather", nil, plugintest.Gateways["rich"]...).Root)
	if !contains(string(scene2), `"values":[40,42,41]`) {
		t.Errorf("tile scene misses the spark series, want 40 42 41: %s", scene2)
	}
}

func TestTidesFailureNeverBlocks(t *testing.T) {
	wttr := fakeWTTR(t)
	tides := fakeTides(t, `{"children": {"tide-chart": {"type":"html","value":"x"}}}`)
	dir := t.TempDir()
	cache := t.TempDir()
	t.Setenv("WX_DIR", dir)
	t.Setenv("WX_WTTR_BASE", wttr+"/")
	t.Setenv("WX_TIDES_BIN", tides)
	t.Setenv("WX_CACHE_DIR", cache)
	bin := plugintest.Build(t, "./cmd/wx")
	g := &plugintest.Gateway{
		Path: bin,
		Name: "wx",
		Env: map[string]string{
			"WX_DIR":       dir,
			"WX_WTTR_BASE": wttr + "/",
			"WX_TIDES_BIN": tides,
			"WX_CACHE_DIR": cache,
		},
	}
	res, err := g.Agent("fetch", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK {
		t.Fatalf("fetch said: %s", res.Error)
	}
	if res2, err := g.Agent("status", nil, true); err != nil || !res2.OK {
		t.Fatalf("status: %v %s", err, res2.Error)
	} else if !contains(res2.Content, "tide section omitted") {
		t.Errorf("status should carry the tides note, got: %s", res2.Content)
	}
	// The tides tile says why it is empty; the weather tile is unbothered.
	p := NewPlugin(context.Background(), dir)
	tscene, _ := json.Marshal(plugintest.Draw(t, p, "tides", nil, plugintest.Gateways["rich"]...).Root)
	if !contains(string(tscene), "tide section omitted") {
		t.Errorf("tides tile should carry the omission note, got: %s", tscene)
	}
	wscene, _ := json.Marshal(plugintest.Draw(t, p, "weather", nil, plugintest.Gateways["rich"]...).Root)
	if contains(string(wscene), "tide section omitted") {
		t.Errorf("weather tile should not mention tides at all, got: %s", wscene)
	}
}

func TestCacheServesWhenFeedDies(t *testing.T) {
	// A wttr that answers once, then is taken away: the cache keeps the
	// tile fed within 2h.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"current_condition": [{"temp_F": "40", "FeelsLikeF": "36",
			"humidity": "90", "windspeedMiles": "3", "winddir16Point": "S",
			"pressure": "1010", "uvIndex": "1", "weatherCode": "113",
			"weatherDesc": [{"value": "Sunny"}]}],
			"weather": [{"date": "2026-12-19", "maxtempF": "43", "mintempF": "37",
			"astronomy": [{"sunrise": "07:57 AM", "sunset": "04:18 PM"}],
			"hourly": [{"time": "1200", "weatherCode": "113", "chanceofrain": "10"}]}]}`)
	}))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	cache := t.TempDir()
	tides := fakeTides(t, goodTides)
	t.Setenv("WX_DIR", dir)
	t.Setenv("WX_WTTR_BASE", srv.URL+"/")
	t.Setenv("WX_TIDES_BIN", tides)
	t.Setenv("WX_CACHE_DIR", cache)
	env := map[string]string{
		"WX_DIR":       dir,
		"WX_WTTR_BASE": srv.URL + "/",
		"WX_TIDES_BIN": tides,
		"WX_CACHE_DIR": cache,
	}
	bin := plugintest.Build(t, "./cmd/wx")
	g := &plugintest.Gateway{Path: bin, Name: "wx", Env: env}
	if res, err := g.Agent("fetch", nil, true); err != nil || !res.OK {
		t.Fatalf("first fetch: %v %s", err, res.Error)
	}
	srv.Close() // the feed dies
	g2 := &plugintest.Gateway{Path: bin, Name: "wx", Env: env}
	res, err := g2.Agent("fetch", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK {
		t.Fatalf("cached fetch said: %s", res.Error)
	}
	if !contains(res.Content, "40°F") && !contains(res.Content, "40") {
		t.Errorf("cached fetch should still report the figures, got: %s", res.Content)
	}
}

func TestUnicodePlaceAccepted(t *testing.T) {
	if !placeRe.MatchString("Zürich") || !placeRe.MatchString("東京") {
		t.Errorf("placeRe refuses Unicode places")
	}
	if placeRe.MatchString("Se@ttle; echo hi") || placeRe.MatchString("$(env)") {
		t.Errorf("placeRe admits shell metacharacters")
	}
	g, dir := testEnv(t)
	res, err := g.Agent("set_place", map[string]any{"place": "Zürich"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK {
		t.Fatalf("set_place Zürich said: %s", res.Error)
	}
	if st := LoadState(filepath.Join(dir, "state.json")); st.Place != "Zürich" {
		t.Errorf("stored place %q, want Zürich", st.Place)
	}
}

func TestCachePrunesOldFiles(t *testing.T) {
	g, _ := testEnv(t)
	cache := os.Getenv("WX_CACHE_DIR")
	old := filepath.Join(cache, "wttr-j1-Bellingham.json")
	if err := os.WriteFile(old, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-72 * time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	fresh := filepath.Join(cache, "wttr-j1-Stanwood.json")
	if err := os.WriteFile(fresh, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Agent("fetch", nil, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("stale cache file survived the prune: %v", err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Errorf("fresh cache file was pruned: %v", err)
	}
}

func TestOldStateFileMigrates(t *testing.T) {
	_, dir := testEnv(t)
	// Shaped like the real pre-tag files the old writer emitted,
	// down to the camelCase data keys the probe looks for.
	old := []byte(`{
	  "place": "Camano+Island",
	  "data": {"Place": "Camano+Island", "Conditions": {"TempF": 39, "Code": "176"},
	           "Forecast": [{"Label": "Today", "High": 42}],
	           "Tides": [], "TidesNote": "",
	           "FetchedAt": "2026-12-20T06:00:00-08:00", "Err": ""},
	  "history": [{"at": "2026-12-20T06:00:00-08:00", "temp_f": 39}],
	  "fetched_at": "2026-12-20T06:00:00-08:00",
	  "err": ""
	}`)
	sp := filepath.Join(dir, "state.json")
	if err := os.WriteFile(sp, old, 0o644); err != nil {
		t.Fatal(err)
	}
	st := LoadState(sp)
	if st.Data != nil {
		t.Errorf("pre-tag Data survived migration: %+v", st.Data)
	}
	if !st.FetchedAt.IsZero() {
		t.Errorf("FetchedAt %v kept after dropping Data; the next draw must refetch", st.FetchedAt)
	}
	if st.Place != "Camano+Island" || len(st.History) != 1 || st.History[0].TempF != 39 {
		t.Errorf("tagged fields lost in migration: place %q history %+v", st.Place, st.History)
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || len(sub) == 0 ||
		func() bool {
			for i := 0; i+len(sub) <= len(s); i++ {
				if s[i:i+len(sub)] == sub {
					return true
				}
			}
			return false
		}())
}

var _ = time.Now
