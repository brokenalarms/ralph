## iOS Simulator

This project has an iOS Simulator that is yours for this task: "{{SIMULATOR_NAME}}" (`{{SIMULATOR_UDID}}`). It is already booted, and the app (`{{IOS_BUNDLE_ID}}`) was uninstalled before you started, so it has no saved data. Use it to see your change working before you finish: tests prove the logic, and only the running app shows what a person would see.

Other simulators on this Mac belong to other sessions. Act only on yours, and never on "booted", which means whichever is running.

Drive it with `{{RALPH_BIN}} sim`, which already knows which simulator and app are yours:

| Command | What it does |
|---|---|
| `{{RALPH_BIN}} sim run` | Builds the app from your working directory, installs it and launches it, replacing a running copy. Prints the build's output only if the build fails. Run it again after each change you want to see. |
| `{{RALPH_BIN}} sim screen` | Lists what is on screen, one line each: type, position in points, label and value. |
| `{{RALPH_BIN}} sim tap "<label>"` | Taps the one element with exactly that label. If several share it, it taps nothing and lists them, so you can pick one by position. |
| `{{RALPH_BIN}} sim tap --at <x> <y>` | Taps a position, in points. |
| `{{RALPH_BIN}} sim swipe <x1> <y1> <x2> <y2>` | Swipes between two positions, in points. |
| `{{RALPH_BIN}} sim type "<text>"` | Types into the field that has the keyboard. |
| `{{RALPH_BIN}} sim button <HOME\|LOCK>` | Presses a hardware button. `LOCK` locks the phone. |
| `{{RALPH_BIN}} sim shot <file.png>` | Saves a screenshot and prints how to turn a position in it into points. Read the file to look at it. |

How to work with it:

- Read the screen with `sim screen` and tap by label. It is faster and surer than working from a picture. Take a screenshot when you need to judge how something looks, or when what you need isn't listed.
- The Lock Screen's Live Activity card and the Dynamic Island are drawn by the system, so `sim screen` doesn't list what is in them. Take a screenshot, find the control, convert its position to points as `sim shot` says, and tap with `--at`. The system's own prompts on the Lock Screen, such as "Allow Live Activities", are listed and can be tapped by label.
- After an action, look again before the next one. A tap that opens a sheet or starts an animation changes every position under it.
- For anything these commands don't cover (permissions, appearance, a push, the status bar), use `xcrun simctl` with the simulator's id, which is also in `$RALPH_SIMULATOR_UDID`.
- A simulator can't show haptics, or sound played over other audio. Say in your summary what you ran and saw in the simulator, what you only tested, and what nobody has tried.
