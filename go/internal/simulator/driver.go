package simulator

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"strconv"
)

// Point is a position on the simulator's screen, in points.
type Point struct {
	X int
	Y int
}

// Element is one accessibility element on screen. Centre is where a tap on it
// lands.
type Element struct {
	Type   string
	Label  string
	Value  string
	Centre Point
}

// ElementNotFoundError is returned when no element on screen has the label.
type ElementNotFoundError struct {
	Label string
}

func (e *ElementNotFoundError) Error() string {
	return fmt.Sprintf("no element labelled %q is on screen", e.Label)
}

// AmbiguousLabelError is returned when several elements share the label, so a
// tap by label cannot choose between them. Matches holds each candidate.
type AmbiguousLabelError struct {
	Label   string
	Matches []Element
}

func (e *AmbiguousLabelError) Error() string {
	return fmt.Sprintf("%d elements are labelled %q", len(e.Matches), e.Label)
}

// BuildError is a failed run of the project's build command. Output is
// everything the command printed.
type BuildError struct {
	Output []byte
	Err    error
}

func (e *BuildError) Error() string { return "build failed: " + e.Err.Error() }
func (e *BuildError) Unwrap() error { return e.Err }

// Driver acts on a started simulator the way a person at the phone would.
type Driver struct {
	session Session
	cmds    commands
}

func NewDriver(session Session) *Driver {
	return &Driver{session: session, cmds: execCommands{}}
}

// Elements lists what is on screen. The Lock Screen's Live Activity and the
// Dynamic Island are drawn by the system and do not appear; they are reached
// by position, from a screenshot.
func (d *Driver) Elements(ctx context.Context) ([]Element, error) {
	out, err := d.cmds.Idb(ctx, "ui", "describe-all", "--udid", d.session.UDID)
	if err != nil {
		return nil, err
	}
	var described []struct {
		Type  string  `json:"type"`
		Label *string `json:"AXLabel"`
		Value *string `json:"AXValue"`
		Frame struct {
			X      float64 `json:"x"`
			Y      float64 `json:"y"`
			Width  float64 `json:"width"`
			Height float64 `json:"height"`
		} `json:"frame"`
	}
	if err := json.Unmarshal(out, &described); err != nil {
		return nil, fmt.Errorf("parse screen description: %w", err)
	}

	elements := make([]Element, 0, len(described))
	for _, item := range described {
		element := Element{
			Type: item.Type,
			Centre: Point{
				X: int(math.Round(item.Frame.X + item.Frame.Width/2)),
				Y: int(math.Round(item.Frame.Y + item.Frame.Height/2)),
			},
		}
		if item.Label != nil {
			element.Label = *item.Label
		}
		if item.Value != nil {
			element.Value = *item.Value
		}
		elements = append(elements, element)
	}
	return elements, nil
}

func (d *Driver) Tap(ctx context.Context, at Point) error {
	_, err := d.cmds.Idb(ctx, "ui", "tap", "--udid", d.session.UDID, strconv.Itoa(at.X), strconv.Itoa(at.Y))
	return err
}

// TapLabel taps the one element with exactly this label and returns it. It
// returns *ElementNotFoundError or *AmbiguousLabelError when there is not
// exactly one.
func (d *Driver) TapLabel(ctx context.Context, label string) (Element, error) {
	elements, err := d.Elements(ctx)
	if err != nil {
		return Element{}, err
	}
	var matches []Element
	for _, element := range elements {
		if element.Label == label {
			matches = append(matches, element)
		}
	}
	switch len(matches) {
	case 0:
		return Element{}, &ElementNotFoundError{Label: label}
	case 1:
		return matches[0], d.Tap(ctx, matches[0].Centre)
	default:
		return Element{}, &AmbiguousLabelError{Label: label, Matches: matches}
	}
}

func (d *Driver) Swipe(ctx context.Context, from, to Point) error {
	_, err := d.cmds.Idb(ctx, "ui", "swipe", "--udid", d.session.UDID,
		strconv.Itoa(from.X), strconv.Itoa(from.Y), strconv.Itoa(to.X), strconv.Itoa(to.Y))
	return err
}

// Type enters text into whatever holds keyboard focus.
func (d *Driver) Type(ctx context.Context, text string) error {
	_, err := d.cmds.Idb(ctx, "ui", "text", "--udid", d.session.UDID, text)
	return err
}

// Button presses a hardware button by idb's name for it, such as HOME or LOCK.
func (d *Driver) Button(ctx context.Context, name string) error {
	_, err := d.cmds.Idb(ctx, "ui", "button", "--udid", d.session.UDID, name)
	return err
}

// Screenshot writes a PNG of the screen to path.
func (d *Driver) Screenshot(ctx context.Context, path string) error {
	_, err := d.cmds.Xcrun(ctx, "simctl", "io", d.session.UDID, "screenshot", "--type=png", path)
	return err
}

// Screen is the simulator's display. Taps and element positions are in
// points; a screenshot is in pixels, Scale pixels to the point.
type Screen struct {
	WidthPoints  int
	HeightPoints int
	Scale        float64
}

func (d *Driver) Screen(ctx context.Context) (Screen, error) {
	out, err := d.cmds.Idb(ctx, "describe", "--udid", d.session.UDID, "--json")
	if err != nil {
		return Screen{}, err
	}
	var described struct {
		Dimensions struct {
			Density      float64 `json:"density"`
			WidthPoints  int     `json:"width_points"`
			HeightPoints int     `json:"height_points"`
		} `json:"screen_dimensions"`
	}
	if err := json.Unmarshal(out, &described); err != nil {
		return Screen{}, fmt.Errorf("parse simulator description: %w", err)
	}
	return Screen{
		WidthPoints:  described.Dimensions.WidthPoints,
		HeightPoints: described.Dimensions.HeightPoints,
		Scale:        described.Dimensions.Density,
	}, nil
}

// Run builds the project's app from the source in dir, installs it and
// launches it, replacing a running copy. A failed build is a *BuildError.
func (d *Driver) Run(ctx context.Context, dir string) error {
	if out, err := d.cmds.Shell(ctx, dir, d.session.Build); err != nil {
		return &BuildError{Output: out, Err: err}
	}
	app := filepath.Join(dir, d.session.AppPath)
	if _, err := d.cmds.Xcrun(ctx, "simctl", "install", d.session.UDID, app); err != nil {
		return fmt.Errorf("install %s: %w", app, err)
	}
	if err := d.Launch(ctx); err != nil {
		return err
	}
	return d.awaitScreen(ctx)
}

// A launch returns before the app can be read: for the first seconds the
// simulator's accessibility service answers with an error. idb itself waits
// several seconds inside each failed read, so the reads are simply repeated.
const screenReadAttempts = 6

// awaitScreen returns once the launched app's screen can be listed, so the
// command an agent runs next does not meet the post-launch error.
func (d *Driver) awaitScreen(ctx context.Context) error {
	var err error
	for attempt := 0; attempt < screenReadAttempts; attempt++ {
		if _, err = d.Elements(ctx); err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return fmt.Errorf("the app launched but its screen could not be read: %w", err)
}

// Launch starts the installed app, ending a running copy first.
func (d *Driver) Launch(ctx context.Context) error {
	_, err := d.cmds.Xcrun(ctx, "simctl", "launch", "--terminate-running-process", d.session.UDID, d.session.BundleID)
	return err
}
