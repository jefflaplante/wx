# wx

The home weather tile as a Conduit plugin — same SDK, same idioms as
[radar](https://github.com/jefflaplante/radar), just sunnier.

One tile, everything the built-in weather tile showed, from the same
sources, drawn as the same pinned scene:

- **Hero** — place, temperature °F, condition icon, "Feels X°, <desc>" delta
- **Six readings** — humidity, wind, barometer (hPa), UV index, sunrise, sunset
- **Forecast** — 3 days from wttr.in's j1 feed (label, icon, high/low, max rain chance)
- **Indoor climate** — live `climate.my_ecobee` entity plus metric bindings to the
  ecobee humidity/temperature sensors; kept current by the client, never fetched here
- **Tides** — four nodes (curve, extremes, provenance, NOAA link) embedded verbatim
  from the Go `tides` tool; a missing binary or failed run omits the section and says
  so in a caption, never blocking the weather

## Sources

| Source | What | Key |
|---|---|---|
| wttr.in `?format=j1` | conditions, astronomy, 3-day forecast | none |
| Home Assistant entities | ecobee thermostat + indoor readings | gateway's own |
| `~/ocgo/bin/tides patch --date <today PT>` | tide nodes | none |

A failed wttr fetch falls back to a cached payload up to 2 h old
(`~/.cache/jules/wttr-j1-<place>.json`); beyond that the tile shows when it last
saw data. A successful fetch prunes cache files older than two days. The timer
refreshes every 30 min.

## Tools

| Tool | Effect | Effect level | What it does |
|---|---|---|---|
| `wx_status` | read | — | the place, when wttr.in was last asked, whether tides joined |
| `wx_fetch` | write | changes `weather` | refresh conditions, forecast and tides now |
| `wx_set_place` | write | changes `weather` | change the wttr.in place (e.g. `Camano+Island`), fetches right away |
| `wx_tick` | timer | — | refresh when stale; called by the gateway |
| `wx_paths` | read | — | where the state file lives and what chose it |

Nothing here is gated: reads, fetches and place changes are all safe.

## Build

```sh
make install        # builds and installs to ~/.local/bin/wx
wx version
wx selftest         # manifest, every tool, every view — live wttr.in + tides
```

State lives in `~/.local/share/wx/state.json` (override: `--dir` or `$WX_DIR`).

## Conduit setup

In `ocgo/config.json` → `plugins.entries`, add:

```json
{
  "name": "wx",
  "path": "~/.local/bin/wx",
  "args": ["conduit"],
  "timeout_seconds": 30,
  "page": "Weather",
  "tiles": ["weather", "tides"],
  "home_tiles": ["weather"],
  "tick": { "tool": "tick", "every_seconds": 1800 }
}
```

Then `conduit config accept` and restart the gateway. The tile replaces the
built-in `weather` tile's job (hide or remove that tile to avoid two weather
tiles side by side).

### Fields

- **`name`** — plugin id; tools appear as `wx_<tool>`
- **`path`** / **`args`** — how the gateway runs the binary (the plugin protocol)
- **`page`** — the page the entry's tiles are born on (`Weather` here, next to radar)
- **`tiles`** — the view names to put on the page, in order; `weather` is the
  weather scene, `tides` the tide chart
- **`home_tiles`** — views that stay on the **first** page although the entry names
  a `page`: the full weather tile stays on Main, the tides tile lives on Weather
- **`tick`** — timer cadence; wttr moves hourly, so 30 min is plenty. One fetch
  refreshes both tiles.

## Presets

The **Place** sheet offers Camano Island (home), Stanwood, Seattle. Any wttr.in
query works through `wx_set_place` — `KSEA`, `48.2,-122.5`, a postcode, Unicode
place names (`Zürich`, `東京`).

## Tests

`make test` runs unit tests against an httptest wttr.in fake and a shell-script
tides fake — no network. `wx selftest` is the live end-to-end run.

## License

[PolyForm Noncommercial 1.0.0](LICENSE): free to use, change and share for any noncommercial purpose.
