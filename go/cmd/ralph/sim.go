package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"

	"github.com/brokenalarms/ralph/internal/simulator"
)

// A single tap or screen read that takes longer than this has hung.
const simActionTimeout = 2 * time.Minute

// Enough of a failed build to show the errors without the whole build log.
const buildFailureTailLines = 80

const simUsage = `Usage: ralph sim <command>

  run                       build the app here, install it and launch it
  screen                    list what is on screen
  tap "<label>"             tap the one element with that label
  tap --at <x> <y>          tap a position, in points
  swipe <x1> <y1> <x2> <y2> swipe between two positions, in points
  type "<text>"             type into the focused field
  button <HOME|LOCK>        press a hardware button
  shot <file.png>           save a screenshot

Acts on the simulator the running ralph loop started for this project.`

// handleSim is the agent-facing simulator command. It acts only on the
// simulator the loop exported to its environment, never on "whichever is
// booted", which may belong to another session.
func handleSim(args []string, out, errOut io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintln(out, simUsage)
		return 0
	}

	session, err := simulator.SessionFromEnv(os.Getenv)
	if err != nil {
		fmt.Fprintf(errOut, "ralph sim: %v. It runs inside a ralph loop whose project sets ios_simulator_device in .ralph/config.toml.\n", err)
		return 1
	}
	driver := simulator.NewDriver(session)

	if err := runSimCommand(driver, args, out); err != nil {
		reportSimError(err, errOut)
		return 1
	}
	return 0
}

var errSimUsage = errors.New("usage")

func runSimCommand(driver *simulator.Driver, args []string, out io.Writer) error {
	verb, rest := args[0], args[1:]

	if verb == "run" {
		dir, err := os.Getwd()
		if err != nil {
			return err
		}
		if err := driver.Run(context.Background(), dir); err != nil {
			return err
		}
		fmt.Fprintln(out, "Built, installed and launched.")
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), simActionTimeout)
	defer cancel()

	switch verb {
	case "screen":
		elements, err := driver.Elements(ctx)
		if err != nil {
			return err
		}
		printElements(out, elements)
		return nil

	case "tap":
		if len(rest) == 3 && rest[0] == "--at" {
			points, err := parsePoints(rest[1:])
			if err != nil {
				return err
			}
			return driver.Tap(ctx, points[0])
		}
		if len(rest) != 1 {
			return errSimUsage
		}
		tapped, err := driver.TapLabel(ctx, rest[0])
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Tapped %s\n", elementLine(tapped))
		return nil

	case "swipe":
		points, err := parsePoints(rest)
		if err != nil || len(points) != 2 {
			return errSimUsage
		}
		return driver.Swipe(ctx, points[0], points[1])

	case "type":
		if len(rest) != 1 {
			return errSimUsage
		}
		return driver.Type(ctx, rest[0])

	case "button":
		if len(rest) != 1 {
			return errSimUsage
		}
		return driver.Button(ctx, rest[0])

	case "shot":
		if len(rest) != 1 {
			return errSimUsage
		}
		if err := driver.Screenshot(ctx, rest[0]); err != nil {
			return err
		}
		screen, err := driver.Screen(ctx)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Saved %s. The screen is %d×%d points and the screenshot has %g pixels to the point: divide a pixel position in the full-size image by %g to get the point to tap. If the image is shown to you scaled down, scale the position back up first.\n",
			rest[0], screen.WidthPoints, screen.HeightPoints, screen.Scale, screen.Scale)
		return nil
	}
	return errSimUsage
}

// parsePoints reads x y pairs.
func parsePoints(args []string) ([]simulator.Point, error) {
	if len(args) == 0 || len(args)%2 != 0 {
		return nil, errSimUsage
	}
	points := make([]simulator.Point, 0, len(args)/2)
	for i := 0; i < len(args); i += 2 {
		x, errX := strconv.Atoi(args[i])
		y, errY := strconv.Atoi(args[i+1])
		if errX != nil || errY != nil {
			return nil, errSimUsage
		}
		points = append(points, simulator.Point{X: x, Y: y})
	}
	return points, nil
}

func elementLine(e simulator.Element) string {
	line := fmt.Sprintf("%-14s (%d,%d)  %q", e.Type, e.Centre.X, e.Centre.Y, e.Label)
	if e.Value != "" {
		line += fmt.Sprintf("  value=%q", e.Value)
	}
	return line
}

// printElements leaves out elements with neither a label nor a value: they
// are layout containers an agent can neither name nor read.
func printElements(out io.Writer, elements []simulator.Element) {
	for _, e := range elements {
		if e.Label == "" && e.Value == "" {
			continue
		}
		fmt.Fprintln(out, elementLine(e))
	}
}

func reportSimError(err error, errOut io.Writer) {
	var buildErr *simulator.BuildError
	var ambiguous *simulator.AmbiguousLabelError
	switch {
	case errors.Is(err, errSimUsage):
		fmt.Fprintln(errOut, simUsage)
	case errors.As(err, &buildErr):
		fmt.Fprintf(errOut, "ralph sim: %v. Nothing was installed. The end of the build's output:\n%s\n", err, lastLines(buildErr.Output, buildFailureTailLines))
	case errors.As(err, &ambiguous):
		fmt.Fprintf(errOut, "ralph sim: %v, so nothing was tapped. Tap one by position with --at:\n", err)
		for _, match := range ambiguous.Matches {
			fmt.Fprintln(errOut, elementLine(match))
		}
	default:
		fmt.Fprintf(errOut, "ralph sim: %v\n", err)
	}
}

func lastLines(output []byte, n int) []byte {
	lines := bytes.Split(bytes.TrimRight(output, "\n"), []byte("\n"))
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return bytes.Join(lines, []byte("\n"))
}
