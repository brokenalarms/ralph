package simulator

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

const (
	testName     = "ralph app"
	testBundleID = "com.example.app"
)

const homeScreen = `[
	{"type":"Application","AXLabel":"App","AXValue":null,"frame":{"x":0,"y":0,"width":402,"height":874}},
	{"type":"Button","AXLabel":"Start","AXValue":null,"frame":{"x":32,"y":433.6,"width":338,"height":56}},
	{"type":"Button","AXLabel":"Log set","AXValue":null,"frame":{"x":340,"y":330,"width":32,"height":40}},
	{"type":"Button","AXLabel":"Log set","AXValue":null,"frame":{"x":340,"y":395,"width":32,"height":40}}
]`

const workoutScreen = `[
	{"type":"Button","AXLabel":"Finish workout","AXValue":"41 min early","frame":{"x":16,"y":700,"width":370,"height":56}}
]`

func testConfig() Config {
	return Config{
		Name:       testName,
		DeviceType: "iPhone 17",
		BundleID:   testBundleID,
		Build:      "make app",
		AppPath:    "build/App.app",
	}
}

func newTestSimulator(cmds *stubCommands) *Simulator {
	return &Simulator{cfg: testConfig(), cmds: cmds}
}

func newTestDriver(cmds *stubCommands, session Session) *Driver {
	return &Driver{session: session, cmds: cmds}
}

type listedDevice struct {
	Name  string `json:"name"`
	UDID  string `json:"udid"`
	State string `json:"state"`
}

// devicesNamed asks the stub Mac, through the same simctl listing production
// reads, for every simulator with the given name.
func devicesNamed(t *testing.T, cmds *stubCommands, name string) []listedDevice {
	t.Helper()
	out, err := cmds.Xcrun(context.Background(), "simctl", "list", "devices", "available", "-j")
	if err != nil {
		t.Fatalf("list devices: %v", err)
	}
	var listing struct {
		Devices map[string][]listedDevice `json:"devices"`
	}
	if err := json.Unmarshal(out, &listing); err != nil {
		t.Fatalf("parse listing: %v", err)
	}
	var found []listedDevice
	for _, devices := range listing.Devices {
		for _, device := range devices {
			if device.Name == name {
				found = append(found, device)
			}
		}
	}
	return found
}

func appInstalled(cmds *stubCommands, udid string) bool {
	_, err := cmds.Xcrun(context.Background(), "simctl", "get_app_container", udid, testBundleID)
	return err == nil
}

// A project's first loop run has no simulator yet. Start must make one and
// leave it booted, or every agent in the run would have nothing to test on.
func TestStart_CreatesAndBootsSimulatorOnFirstUse(t *testing.T) {
	cmds := newStubCommands(stubCommandsConfig{Devices: []string{"iPhone 17"}})

	session, err := newTestSimulator(cmds).Start(context.Background())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	found := devicesNamed(t, cmds, testName)
	if len(found) != 1 {
		t.Fatalf("want 1 simulator named %q, got %d", testName, len(found))
	}
	if found[0].State != "Booted" {
		t.Errorf("simulator state = %q, want Booted", found[0].State)
	}
	if session.UDID != found[0].UDID {
		t.Errorf("session UDID = %q, want the created simulator's %q", session.UDID, found[0].UDID)
	}
}

// Reusing one simulator across loop runs is the point of naming it after the
// project: a second run must boot the existing one, not pile up copies.
func TestStart_ReusesExistingSimulator(t *testing.T) {
	cmds := newStubCommands(stubCommandsConfig{Devices: []string{testName}})
	existing := devicesNamed(t, cmds, testName)[0]

	session, err := newTestSimulator(cmds).Start(context.Background())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	found := devicesNamed(t, cmds, testName)
	if len(found) != 1 {
		t.Fatalf("want the 1 existing simulator, got %d", len(found))
	}
	if session.UDID != existing.UDID {
		t.Errorf("session UDID = %q, want existing %q", session.UDID, existing.UDID)
	}
	if found[0].State != "Booted" {
		t.Errorf("simulator state = %q, want Booted", found[0].State)
	}
}

// Without idb an agent cannot tap anything. The loop must learn that before
// it starts, as a typed error it can report, and must not create a simulator
// it cannot use.
func TestStart_ReportsMissingToolBeforeTouchingSimulators(t *testing.T) {
	cmds := newStubCommands(stubCommandsConfig{MissingTools: []string{"idb"}})

	_, err := newTestSimulator(cmds).Start(context.Background())

	var missing *ToolMissingError
	if !errors.As(err, &missing) {
		t.Fatalf("Start error = %v, want *ToolMissingError", err)
	}
	if missing.Tool != "idb" {
		t.Errorf("missing tool = %q, want idb", missing.Tool)
	}
	if found := devicesNamed(t, cmds, testName); len(found) != 0 {
		t.Errorf("a simulator was created despite the missing tool")
	}
}

// One simulator serves every task in a run, so the app one task installed,
// with the data it saved, must be gone before the next task's agent starts.
func TestResetApp_RemovesInstalledApp(t *testing.T) {
	cmds := newStubCommands(stubCommandsConfig{
		Devices:       []string{testName},
		InstalledApps: []string{testBundleID},
	})
	sim := newTestSimulator(cmds)
	session, err := sim.Start(context.Background())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !appInstalled(cmds, session.UDID) {
		t.Fatal("precondition: app should start installed")
	}

	if err := sim.ResetApp(context.Background()); err != nil {
		t.Fatalf("ResetApp: %v", err)
	}

	if appInstalled(cmds, session.UDID) {
		t.Error("app is still installed after ResetApp")
	}
}

// The loop stops the simulator on exit so an idle Mac is not left running
// one, and keeps it so the next run starts quickly.
func TestStop_ShutsDownAndKeepsSimulator(t *testing.T) {
	cmds := newStubCommands(stubCommandsConfig{Devices: []string{testName}})
	sim := newTestSimulator(cmds)
	if _, err := sim.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	if err := sim.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	found := devicesNamed(t, cmds, testName)
	if len(found) != 1 {
		t.Fatalf("want the simulator kept, got %d", len(found))
	}
	if found[0].State != "Shutdown" {
		t.Errorf("simulator state = %q, want Shutdown", found[0].State)
	}
}

// Seen on a real simulator: idb's background companion outlives a shutdown,
// and after the next boot every tap fails while screen reads still work. A
// loop run that follows an earlier one must still be able to tap. The first
// run taps, so a companion exists when the simulator shuts down; the tap in
// the second run fails unless Start or Stop replaced that companion.
func TestStart_TapsWorkAfterAnEarlierRunShutTheSimulatorDown(t *testing.T) {
	cmds := newStubCommands(stubCommandsConfig{Devices: []string{testName}, Screen: homeScreen})
	ctx := context.Background()
	dir := t.TempDir()

	firstRun := newTestSimulator(cmds)
	session, err := firstRun.Start(ctx)
	if err != nil {
		t.Fatalf("first Start: %v", err)
	}
	driver := newTestDriver(cmds, session)
	if err := driver.Run(ctx, dir); err != nil {
		t.Fatalf("first Run: %v", err)
	}
	if _, err := driver.TapLabel(ctx, "Start"); err != nil {
		t.Fatalf("tap in first run: %v", err)
	}
	if err := firstRun.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	session, err = newTestSimulator(cmds).Start(ctx)
	if err != nil {
		t.Fatalf("second Start: %v", err)
	}
	driver = newTestDriver(cmds, session)
	if err := driver.Run(ctx, dir); err != nil {
		t.Fatalf("second Run: %v", err)
	}
	if _, err := driver.TapLabel(ctx, "Start"); err != nil {
		t.Errorf("tap in second run: %v", err)
	}
}

// A loop that was killed never ran Stop, so the stale companion is still
// there when the next run starts. Start alone must clear it.
func TestStart_ClearsCompanionLeftByAKilledRun(t *testing.T) {
	cmds := newStubCommands(stubCommandsConfig{Devices: []string{testName}, Screen: homeScreen})
	ctx := context.Background()
	dir := t.TempDir()

	session, err := newTestSimulator(cmds).Start(ctx)
	if err != nil {
		t.Fatalf("first Start: %v", err)
	}
	driver := newTestDriver(cmds, session)
	if err := driver.Run(ctx, dir); err != nil {
		t.Fatalf("first Run: %v", err)
	}
	if _, err := cmds.Xcrun(ctx, "simctl", "shutdown", session.UDID); err != nil {
		t.Fatalf("shutdown behind the loop's back: %v", err)
	}

	session, err = newTestSimulator(cmds).Start(ctx)
	if err != nil {
		t.Fatalf("second Start: %v", err)
	}
	driver = newTestDriver(cmds, session)
	if err := driver.Run(ctx, dir); err != nil {
		t.Fatalf("second Run: %v", err)
	}
	if _, err := driver.TapLabel(ctx, "Start"); err != nil {
		t.Errorf("tap after a killed run: %v", err)
	}
}

// `ralph sim` runs in a separate process from the loop and learns which
// simulator is its own only from the environment the loop exported.
func TestSessionFromEnv_RoundTripsExportedSession(t *testing.T) {
	exported := Session{UDID: "UDID-1", BundleID: testBundleID, Build: "make app", AppPath: "build/App.app"}
	env := exported.Env()

	got, err := SessionFromEnv(func(key string) string { return env[key] })
	if err != nil {
		t.Fatalf("SessionFromEnv: %v", err)
	}
	if got != exported {
		t.Errorf("session = %+v, want %+v", got, exported)
	}
}

// Outside a loop with simulator support there is no simulator to act on, and
// `ralph sim` must say so rather than act on whichever one happens to be
// booted, which may belong to another session.
func TestSessionFromEnv_NoSimulator(t *testing.T) {
	_, err := SessionFromEnv(func(string) string { return "" })
	if !errors.Is(err, ErrNoSimulator) {
		t.Errorf("error = %v, want ErrNoSimulator", err)
	}
}

func startedDriver(t *testing.T, cfg stubCommandsConfig) (*Driver, *stubCommands, Session) {
	t.Helper()
	cfg.Devices = []string{testName}
	cmds := newStubCommands(cfg)
	session, err := newTestSimulator(cmds).Start(context.Background())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	return newTestDriver(cmds, session), cmds, session
}

// An agent checks its change by building it and opening it. Run must leave
// the freshly built app installed and on screen.
func TestRun_BuildsInstallsAndLaunches(t *testing.T) {
	driver, cmds, session := startedDriver(t, stubCommandsConfig{Screen: homeScreen})

	if err := driver.Run(context.Background(), t.TempDir()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if !appInstalled(cmds, session.UDID) {
		t.Error("app is not installed after Run")
	}
	elements, err := driver.Elements(context.Background())
	if err != nil {
		t.Fatalf("Elements: %v", err)
	}
	if len(elements) == 0 {
		t.Error("nothing on screen after Run: the app was not launched")
	}
}

// Seen on a real simulator: the first screen read after a launch fails while
// the app starts. Run must not return until the screen can be read, or the
// agent's very next command fails and it has to work out why. The stub fails
// the first two reads, so a Run that returned straight after launching would
// leave the next read failing here.
func TestRun_ReturnsOnlyOnceScreenIsReadable(t *testing.T) {
	driver, _, _ := startedDriver(t, stubCommandsConfig{
		Screen:                     homeScreen,
		UnreadableReadsAfterLaunch: 2,
	})

	if err := driver.Run(context.Background(), t.TempDir()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	elements, err := driver.Elements(context.Background())
	if err != nil {
		t.Fatalf("first read after Run failed: %v", err)
	}
	if len(elements) == 0 {
		t.Error("nothing on screen after Run")
	}
}

// An app that never becomes readable is reported, not waited on forever.
func TestRun_GivesUpWhenScreenNeverBecomesReadable(t *testing.T) {
	driver, _, _ := startedDriver(t, stubCommandsConfig{
		Screen:                     homeScreen,
		UnreadableReadsAfterLaunch: screenReadAttempts + 1,
	})

	if err := driver.Run(context.Background(), t.TempDir()); err == nil {
		t.Fatal("Run succeeded though the screen never became readable")
	}
}

// When the agent's change does not compile, it needs the compiler's output,
// and a stale build must not be installed in its place.
func TestRun_FailedBuildReturnsOutputAndInstallsNothing(t *testing.T) {
	driver, cmds, session := startedDriver(t, stubCommandsConfig{
		BuildOutput: "error: cannot find 'Foo' in scope",
		BuildErr:    errors.New("exit status 65"),
	})

	err := driver.Run(context.Background(), t.TempDir())

	var buildErr *BuildError
	if !errors.As(err, &buildErr) {
		t.Fatalf("Run error = %v, want *BuildError", err)
	}
	if string(buildErr.Output) != "error: cannot find 'Foo' in scope" {
		t.Errorf("build output = %q", buildErr.Output)
	}
	if appInstalled(cmds, session.UDID) {
		t.Error("an app was installed after a failed build")
	}
}

func launchedDriver(t *testing.T, cfg stubCommandsConfig) *Driver {
	t.Helper()
	driver, _, _ := startedDriver(t, cfg)
	if err := driver.Run(context.Background(), t.TempDir()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	return driver
}

// Elements is what lets an agent tap by name: each element must carry its
// label, its value and the point at the middle of its frame.
func TestElements_ReportsLabelValueAndCentre(t *testing.T) {
	driver := launchedDriver(t, stubCommandsConfig{Screen: workoutScreen})

	elements, err := driver.Elements(context.Background())
	if err != nil {
		t.Fatalf("Elements: %v", err)
	}

	want := Element{Type: "Button", Label: "Finish workout", Value: "41 min early", Centre: Point{X: 201, Y: 728}}
	if len(elements) != 1 || elements[0] != want {
		t.Errorf("elements = %+v, want [%+v]", elements, want)
	}
}

// Lock Screen cards are reached by position from a screenshot, which is in
// pixels while taps are in points. Screen gives the agent the factor between
// the two, so it is read from the simulator and never guessed.
func TestScreen_ReportsPointsAndScale(t *testing.T) {
	driver, _, _ := startedDriver(t, stubCommandsConfig{})

	screen, err := driver.Screen(context.Background())
	if err != nil {
		t.Fatalf("Screen: %v", err)
	}

	want := Screen{WidthPoints: 402, HeightPoints: 874, Scale: 3}
	if screen != want {
		t.Errorf("screen = %+v, want %+v", screen, want)
	}
}

// Tapping by label must land on that element: the screen moves on only if
// the tap hit the middle of "Start".
func TestTapLabel_TapsTheLabelledElement(t *testing.T) {
	driver := launchedDriver(t, stubCommandsConfig{
		Screen:     homeScreen,
		TapScreens: map[Point]string{{X: 201, Y: 462}: workoutScreen},
	})

	tapped, err := driver.TapLabel(context.Background(), "Start")
	if err != nil {
		t.Fatalf("TapLabel: %v", err)
	}
	if tapped.Label != "Start" {
		t.Errorf("tapped %q, want Start", tapped.Label)
	}

	elements, err := driver.Elements(context.Background())
	if err != nil {
		t.Fatalf("Elements: %v", err)
	}
	if len(elements) != 1 || elements[0].Label != "Finish workout" {
		t.Errorf("screen after tap = %+v, want the workout screen", elements)
	}
}

// A label that is not on screen is a typed error the command can report; it
// must not fall back to tapping something else.
func TestTapLabel_UnknownLabel(t *testing.T) {
	driver := launchedDriver(t, stubCommandsConfig{Screen: homeScreen})

	_, err := driver.TapLabel(context.Background(), "Finish workout")

	var notFound *ElementNotFoundError
	if !errors.As(err, &notFound) {
		t.Fatalf("error = %v, want *ElementNotFoundError", err)
	}
}

// Set rows repeat the same "Log set" label. Tapping the first would log the
// wrong set without the agent knowing, so the tap is refused and the agent is
// given every candidate to choose from by position.
func TestTapLabel_AmbiguousLabelTapsNothing(t *testing.T) {
	driver := launchedDriver(t, stubCommandsConfig{
		Screen: homeScreen,
		TapScreens: map[Point]string{
			{X: 356, Y: 350}: workoutScreen,
			{X: 356, Y: 415}: workoutScreen,
		},
	})

	_, err := driver.TapLabel(context.Background(), "Log set")

	var ambiguous *AmbiguousLabelError
	if !errors.As(err, &ambiguous) {
		t.Fatalf("error = %v, want *AmbiguousLabelError", err)
	}
	if len(ambiguous.Matches) != 2 {
		t.Errorf("matches = %d, want 2", len(ambiguous.Matches))
	}
	elements, err := driver.Elements(context.Background())
	if err != nil {
		t.Fatalf("Elements: %v", err)
	}
	if len(elements) != 4 {
		t.Errorf("screen changed after a refused tap: %+v", elements)
	}
}
