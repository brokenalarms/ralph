package git

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// bodyRecordingGitHub records, in events, the body of each pull request
// created through it.
type bodyRecordingGitHub struct {
	gitHub
	events *[]string
}

func (g *bodyRecordingGitHub) CreatePR(ctx context.Context, opts CreatePROpts) (int, error) {
	*g.events = append(*g.events, "pull request created:\n"+opts.Body)
	return g.gitHub.CreatePR(ctx, opts)
}

func shipWithEvidence(t *testing.T, publishErr error) (events []string) {
	t.Helper()
	gh := &bodyRecordingGitHub{gitHub: newStubGitHub(StubGitHubConfig{Available: true}), events: &events}
	infra := shipInfra{
		hooks: &stubShipHooks{
			PushFn: func(context.Context) error {
				events = append(events, "branch pushed")
				return nil
			},
			PublishEvidenceFn: func(dir string, files []string) error {
				events = append(events, "screenshots pushed: "+dir+" "+strings.Join(files, ","))
				return publishErr
			},
		},
		logger: discardLog{},
	}
	opts := ShipOpts{
		TaskID:    "app-122",
		TaskTitle: "Hold the finish time during a rest",
		Summary:   "Held the finish time",
		Simulator: &SimulatorEvidence{
			Seen:       []SimulatorSighting{{What: "Started a rest; the finish time stayed put", Screenshot: "/state/shots/rest.png"}},
			TestedOnly: []string{"The Lock Screen card"},
			Untried:    []string{"The haptic"},
		},
	}
	if _, err := shipPR(context.Background(), gh, "/wt", "ralph/app-122", "https://github.com/acme/app.git", opts, infra); err != nil {
		t.Fatalf("shipPR: %v", err)
	}
	return events
}

// A pull request must show its screenshots from the moment it exists, so the
// screenshots are pushed after the branch and before the pull request is
// created, and the body the pull request is created with links each one on
// the evidence branch under the bead's id.
func TestShipPR_PushesScreenshotsBeforeCreatingThePullRequestThatShowsThem(t *testing.T) {
	events := shipWithEvidence(t, nil)

	if len(events) != 3 {
		t.Fatalf("expected branch push, screenshot push and pull request creation, got %q", events)
	}
	if events[0] != "branch pushed" {
		t.Errorf("first event = %q, want the branch push", events[0])
	}
	if events[1] != "screenshots pushed: app-122 /state/shots/rest.png" {
		t.Errorf("second event = %q, want the screenshots pushed under the bead id", events[1])
	}
	body, created := strings.CutPrefix(events[2], "pull request created:\n")
	if !created {
		t.Fatalf("third event = %q, want the pull request creation", events[2])
	}
	for _, want := range []string{
		"## Seen in the simulator",
		"Started a rest; the finish time stayed put",
		"![screenshot](https://github.com/acme/app/blob/ralph/evidence/app-122/rest.png?raw=true)",
		"The Lock Screen card",
		"The haptic",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("pull request body is missing %q:\n%s", want, body)
		}
	}
}

// Screenshots that cannot be pushed must not cost the bead its pull request:
// it is still created, listing what was seen without linking an image that
// is not there.
func TestShipPR_ScreenshotPushFailure_StillCreatesThePullRequest(t *testing.T) {
	events := shipWithEvidence(t, errors.New("remote rejected"))

	body, created := strings.CutPrefix(events[len(events)-1], "pull request created:\n")
	if !created {
		t.Fatalf("expected a pull request to be created, got %q", events)
	}
	if !strings.Contains(body, "Started a rest; the finish time stayed put") {
		t.Errorf("expected the sighting to be listed:\n%s", body)
	}
	if strings.Contains(body, "![screenshot]") {
		t.Errorf("expected no image link for screenshots that were not pushed:\n%s", body)
	}
}

func evidenceRepo(t *testing.T) (r *repo, bare string) {
	t.Helper()
	project, bare := initBareRepoWithOrigin(t)
	return newRepoForTest(Config{
		ProjectDir: project,
		BaseBranch: "main",
		RalphDir:   filepath.Join(project, ".ralph"),
		Logger:     &testLog{},
	}, nil, withRunner(&execRunner{})), bare
}

func screenshot(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// The screenshots a pull request links to have to be on origin, at the path
// the link names, and the branch that holds them must stay out of the
// project: no shared history with main, no local branch, nothing checked out.
func TestPublishEvidence_StartsAnOrphanBranchOnOrigin(t *testing.T) {
	r, bare := evidenceRepo(t)
	shot := screenshot(t, "rest.png", "first screenshot")

	if err := r.publishEvidence(context.Background(), "app-122", []string{shot}); err != nil {
		t.Fatalf("publishEvidence: %v", err)
	}

	if got := gitOutput(bare, "show", "ralph/evidence:app-122/rest.png"); got != "first screenshot" {
		t.Errorf("screenshot on origin = %q, want the file's content", got)
	}
	if got := gitOutput(bare, "merge-base", "main", "ralph/evidence"); got != "" {
		t.Errorf("the evidence branch shares history with main (merge base %s)", got)
	}
	if refExists(r.projectDir, "refs/heads/ralph/evidence") {
		t.Error("publishing created a local ralph/evidence branch")
	}
	if status := gitOutput(r.projectDir, "status", "--porcelain"); status != "" {
		t.Errorf("publishing changed the project checkout: %q", status)
	}
}

// Each bead adds to the one branch. Publishing for a second bead must keep
// the first bead's screenshots, or earlier pull requests lose their images.
func TestPublishEvidence_AddsToTheExistingBranch(t *testing.T) {
	r, bare := evidenceRepo(t)
	ctx := context.Background()

	if err := r.publishEvidence(ctx, "app-122", []string{screenshot(t, "rest.png", "first screenshot")}); err != nil {
		t.Fatalf("first publishEvidence: %v", err)
	}
	if err := r.publishEvidence(ctx, "app-123", []string{screenshot(t, "sheet.png", "second screenshot")}); err != nil {
		t.Fatalf("second publishEvidence: %v", err)
	}

	if got := gitOutput(bare, "show", "ralph/evidence:app-122/rest.png"); got != "first screenshot" {
		t.Errorf("first bead's screenshot = %q after the second publish", got)
	}
	if got := gitOutput(bare, "show", "ralph/evidence:app-123/sheet.png"); got != "second screenshot" {
		t.Errorf("second bead's screenshot = %q", got)
	}
	if got := gitOutput(bare, "rev-list", "--count", "ralph/evidence"); got != "2" {
		t.Errorf("evidence branch has %s commits, want 2", got)
	}
}
