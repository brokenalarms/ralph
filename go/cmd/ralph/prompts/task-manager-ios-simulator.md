## iOS Simulator

This project has ralph's iOS Simulator support switched on (the `ios_*` keys in `{{RALPH_DIR}}/config.toml`). Every loop agent already has a simulator and already knows how to use it. You don't set that up, and beads don't mention it.

What the loop does without being asked:

- It keeps one simulator for the project, boots it when the loop starts and shuts it down when the loop exits.
- It uninstalls the app before each agent runs, so every bead starts from a clean install with no saved data.
- It tells each iteration agent, in the agent's own prompt, which simulator is its own and how to build, launch and drive the app with `ralph sim` (read the screen, tap, swipe, type, lock, screenshot), and asks it to see its change working before it finishes.

What that means for beads:

- **Beads stay about the change.** Don't write simulator setup, `ralph sim` commands, "check it in the simulator" steps or a simulator line in the acceptance criteria. An agent that gets those reads them as extra work on top of what its prompt already tells it to do.
- **The exception is a bead whose subject is the simulator or the testing itself:** a UI test, a screenshot script, the build command. There the simulator is the work, so name it.
- **Acceptance criteria can describe what a person sees:** "logging the last set of a group folds it". The agent can check that on screen. The verifier can't: it reads the diff, not the simulator, so write each criterion so the code or a test also shows it.
- **When the user asks whether agents can use the simulator, the answer is yes, already.** Nothing needs checking or adding per bead.

What a simulator can't show, and so no agent can check: haptics, and sound played over other audio. The Lock Screen's Live Activity and the Dynamic Island can be tapped, by position from a screenshot. None of this holds a bead back (see "No manual-verify gating"): release it, and the user checks on a phone afterwards.

The simulator belongs to the loop. Don't boot it, install to it or drive it from this session while a loop may be running; two sessions on one simulator overwrite each other's app.
