// selftest.go — one command that exercises the whole plugin in
// process: the manifest, every tool (with the CLI origin, as the
// gateway's `conduit plugins call` does) and every view. It asks wttr.in
// and the tides tool for real, so a green run is an install that works,
// with no environment variables or flags.
package wx

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jefflaplante/aegis-plugin-sdk/plugin"
	"github.com/jefflaplante/aegis-plugin-sdk/protocol"
)

// Selftest runs every manifest entry and keeps one check per entry.
type Selftest struct {
	p      *plugin.Plugin
	checks []check
	spent  time.Duration
}

// check is one run verb and how it went.
type check struct {
	name   string
	ok     bool
	secs   float64
	detail string
	err    string
}

// NewSelftest builds the runner over the plugin as an install serves
// it. dirFlag is the --dir value ("" for the default resolution).
func NewSelftest(ctx context.Context, dirFlag string) *Selftest {
	return &Selftest{p: NewPlugin(ctx, dirFlag)}
}

func (s *Selftest) run(name string, fn func() (string, error)) {
	start := time.Now()
	detail, err := fn()
	elapsed := time.Since(start)
	s.spent += elapsed
	c := check{name: name, secs: elapsed.Seconds(),
		detail: strings.ReplaceAll(strings.TrimSpace(detail), "\n", " | "), ok: true}
	if err != nil {
		c.ok = false
		c.err = err.Error()
	}
	s.checks = append(s.checks, c)
}

// Report runs everything, prints the report and returns the exit
// code: 0 when every check passed.
func (s *Selftest) Report(w io.Writer) int {
	m := s.p.Manifest()
	fmt.Fprintf(w, "wx selftest — plugin %s v%s, protocol %d, %d tools, %d views\n\n",
		m.Name, m.Version, m.Protocol, len(m.Tools), len(m.Views))

	for _, t := range m.Tools {
		s.run("call "+t.Name, func() (string, error) { return s.callTool(t.Name) })
	}
	for _, v := range m.Views {
		s.run("view "+v.Name, func() (string, error) { return s.view(v.Name) })
	}

	fails := 0
	for _, c := range s.checks {
		if !c.ok {
			fails++
		}
		state := "ok"
		if !c.ok {
			state = "FAIL"
		}
		fmt.Fprintf(w, "%-16s %-4s %5.1fs  %s\n", c.name, state, c.secs, c.detail)
		if c.err != "" {
			fmt.Fprintf(w, "%-16s            └─ %s\n", "", c.err)
		}
	}

	if fails == 0 {
		fmt.Fprintf(w, "\nall %d checks green in %.1fs — wttr.in and tides asked for real.\n", len(s.checks), s.spent.Seconds())
		return 0
	}
	fmt.Fprintf(w, "\n%d of %d checks failed in %.1fs.\n", fails, len(s.checks), s.spent.Seconds())
	return 1
}

// callTool calls one tool as the command line would. set_place gets
// the current state's own place, so the run exercises the write path
// without moving the place.
func (s *Selftest) callTool(name string) (string, error) {
	args := json.RawMessage("{}")
	if name == "set_place" {
		res, err := s.p.Call("status", args, protocol.CallContext{Origin: protocol.OriginCLI})
		if err != nil {
			return "", err
		}
		if !res.OK {
			return "", fmt.Errorf("status before set_place: %s", res.Error)
		}
		var st struct {
			Place string `json:"place"`
		}
		raw, _ := json.Marshal(res.Data)
		if err := json.Unmarshal(raw, &st); err != nil {
			return "", fmt.Errorf("reading state from status: %w", err)
		}
		args, _ = json.Marshal(map[string]any{"place": st.Place})
	}
	res, err := s.p.Call(name, args, protocol.CallContext{Origin: protocol.OriginCLI})
	if err != nil {
		return "", err
	}
	if !res.OK {
		return "", fmt.Errorf("%s", res.Error)
	}
	detail := res.Content
	if name == "tick" && res.NextTickSeconds > 0 {
		detail += fmt.Sprintf(" (next in %.0fs)", res.NextTickSeconds)
	}
	if len(res.Changed) > 0 {
		detail += " — changed " + strings.Join(res.Changed, ",")
	}
	return detail, nil
}

// view draws one view the way a person's terminal would (the full
// capability set) and summarizes the scene.
func (s *Selftest) view(name string) (string, error) {
	res, err := s.p.View(protocol.ViewRequest{View: name, Supports: plugin.AllCapabilities})
	if err != nil {
		return "", err
	}
	if res.Error != "" {
		return "", fmt.Errorf("%s", res.Error)
	}
	return fmt.Sprintf("%q span %d, %d nodes", res.Title, res.Span, countNodes(res.Root)), nil
}

// countNodes counts the nodes of a scene tree, however it was typed.
func countNodes(n any) int {
	raw, err := json.Marshal(n)
	if err != nil {
		return 0
	}
	var tree any
	if json.Unmarshal(raw, &tree) != nil {
		return 0
	}
	switch v := tree.(type) {
	case map[string]any:
		c := 1
		for _, x := range v {
			c += countNodes(x)
		}
		return c
	case []any:
		c := 0
		for _, x := range v {
			c += countNodes(x)
		}
		return c
	}
	return 0
}
