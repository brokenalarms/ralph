package git

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/brokenalarms/ralph/internal/logging"
)

// evidenceBranch is the orphan branch on origin that holds the screenshots
// pull requests show. GitHub has no API for attaching an image to a pull
// request, so the images live in the repository and the body links to them.
const evidenceBranch = "ralph/evidence"

// evidenceRef is the local copy of evidenceBranch. It sits outside
// refs/heads so it is never a branch the worktree and stack code can see.
const evidenceRef = "refs/ralph/evidence"

// SimulatorEvidence is what an agent reported about checking its change in
// the iOS Simulator, for filing on the pull request.
type SimulatorEvidence struct {
	Seen       []SimulatorSighting
	TestedOnly []string
	Untried    []string
}

// SimulatorSighting is one change the agent watched happen, and the local
// path of the screenshot that shows it.
type SimulatorSighting struct {
	What       string
	Screenshot string
}

// simulatorSection is SimulatorEvidence as the pull request shows it: each
// screenshot is the URL it was published at, or "" when it could not be.
type simulatorSection struct {
	Seen       []publishedSighting
	TestedOnly []string
	Untried    []string
}

type publishedSighting struct {
	What     string
	ImageURL string
}

// publishSimulatorEvidence pushes the evidence's screenshots to origin and
// returns the section describing them. A failed push costs the pull request
// its images, never the pull request itself.
func publishSimulatorEvidence(ctx context.Context, remoteURL string, opts ShipOpts, infra shipInfra) *simulatorSection {
	evidence := opts.Simulator
	if evidence == nil {
		return nil
	}
	section := &simulatorSection{TestedOnly: evidence.TestedOnly, Untried: evidence.Untried}

	dir := opts.TaskID
	nwo := NWOFromRemote(remoteURL)
	published := false
	if len(evidence.Seen) > 0 && dir != "" && nwo != "" {
		files := make([]string, len(evidence.Seen))
		for i, sighting := range evidence.Seen {
			files[i] = sighting.Screenshot
		}
		err := infra.hooks.publishEvidence(ctx, dir, files)
		published = err == nil
		if err != nil && infra.logger != nil {
			infra.logger.Emit(logging.Opts{Domain: logging.Git, Level: logging.Warn}, "Simulator screenshots could not be pushed to %s — the pull request will list them without images: %v", evidenceBranch, err)
		}
	}

	for _, sighting := range evidence.Seen {
		entry := publishedSighting{What: sighting.What}
		if published {
			entry.ImageURL = fmt.Sprintf("https://github.com/%s/blob/%s/%s/%s?raw=true",
				nwo, evidenceBranch, url.PathEscape(dir), url.PathEscape(filepath.Base(sighting.Screenshot)))
		}
		section.Seen = append(section.Seen, entry)
	}
	return section
}

func singleLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func markdownList(items []string) string {
	lines := make([]string, len(items))
	for i, item := range items {
		lines[i] = "- " + singleLine(item)
	}
	return strings.Join(lines, "\n")
}

func (s *simulatorSection) markdown() string {
	var b strings.Builder
	b.WriteString("## Seen in the simulator\n")
	if len(s.Seen) == 0 {
		b.WriteString("Nothing was watched in the simulator.")
	}
	for i, sighting := range s.Seen {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString("- " + singleLine(sighting.What) + "\n\n")
		if sighting.ImageURL == "" {
			b.WriteString("  The screenshot could not be attached.")
		} else {
			b.WriteString("  ![screenshot](" + sighting.ImageURL + ")")
		}
	}
	if len(s.TestedOnly) > 0 {
		b.WriteString("\n\n### Only tested\n" + markdownList(s.TestedOnly))
	}
	if len(s.Untried) > 0 {
		b.WriteString("\n\n### Not tried\n" + markdownList(s.Untried))
	}
	return b.String()
}

// publishEvidence adds files under dir/ on origin's evidence branch, starting
// the branch when it does not exist yet.
//
// The commit is built in a scratch repository from the branch's tree alone:
// the branch shares no history with the project and grows with every pull
// request, so it is never checked out, here or in a worktree.
func (r *repo) publishEvidence(ctx context.Context, dir string, files []string) error {
	run := r.run()
	project := r.projectDir

	// A leftover local ref would resurrect a branch deleted on origin.
	_, _ = run.Run(ctx, project, "update-ref", "-d", evidenceRef)
	_, _ = run.Run(ctx, project, "fetch", "-q", "origin", "+refs/heads/"+evidenceBranch+":"+evidenceRef)
	branchExists := r.refExists(project, evidenceRef)

	scratch, err := os.MkdirTemp("", "ralph-evidence-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)

	steps := [][]string{{"init", "-q"}}
	if branchExists {
		steps = append(steps,
			[]string{"fetch", "-q", project, evidenceRef},
			[]string{"reset", "-q", "--soft", "FETCH_HEAD"},
			[]string{"read-tree", "HEAD"},
		)
	}
	for _, step := range steps {
		if _, err := run.Run(ctx, scratch, step...); err != nil {
			return fmt.Errorf("git %s: %w", step[0], err)
		}
	}

	for _, file := range files {
		if err := copyFile(file, filepath.Join(scratch, dir, filepath.Base(file))); err != nil {
			return err
		}
	}
	if _, err := run.Run(ctx, scratch, "add", "--", dir); err != nil {
		return fmt.Errorf("git add: %w", err)
	}
	if staged, _ := run.Run(ctx, scratch, "diff", "--cached", "--name-only"); staged == "" && branchExists {
		return nil
	}

	commit := []string{
		"-c", "user.name=ralph", "-c", "user.email=ralph@localhost", "-c", "commit.gpgsign=false",
		"commit", "-q", "--no-verify", "-m", dir + ": simulator screenshots",
	}
	if _, err := run.Run(ctx, scratch, commit...); err != nil {
		return fmt.Errorf("git commit: %w", err)
	}
	if _, err := run.Run(ctx, project, "fetch", "-q", scratch, "+HEAD:"+evidenceRef); err != nil {
		return fmt.Errorf("git fetch: %w", err)
	}
	if _, err := run.Run(ctx, project, "push", "-q", "origin", evidenceRef+":refs/heads/"+evidenceBranch); err != nil {
		return fmt.Errorf("git push: %w", err)
	}
	return nil
}

func copyFile(from, to string) error {
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	dst, err := os.Create(to)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		return err
	}
	return dst.Close()
}
