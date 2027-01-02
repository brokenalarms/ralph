Finding something close calls for a judgement, not a yes or no. Compare the question each one answers, not how the lines look.

1. **Use it** when it already answers the question.
2. **Make it generic** when it answers the same question with something fixed that varies here. Pass that in, as data or as a small check, where the function already lives, and update its callers and tests. Example: an "is this element clipped?" check measured the page itself. It gained an argument for how to measure, so one pass with cached sizes and a one-off check now share it.
3. **Pull out the shared part** when only some of it overlaps, and build both from that. Example: "is it clipped?" and "how much of it still shows?" walk up the same parents. The walk became one function under both, and each keeps its own answer.
4. **Keep them apart** when it is a different question that only looks similar, and say why in a comment beside the new one. Example: "can people see this?" and "can a hint be placed here?" both test size and position, but a transparent checkbox fails the first and passes the second. They share the position check and stay two functions.

Shared code is not fixed. A helper beside it that adapts its input or output for one caller, or a wrapper that adds the case it lacks, is a second home for the same question; widen the shared code instead.

Write it so any module can call it the same way: stateless, knowing nothing of who calls it, and taking what varies as arguments — data, or a function when what varies is behaviour. Name each parameter for the thing that varies — what to measure, which list to search, how to format. This is about the shape of the code, not about features nobody has asked for. A parameter named for a caller or a mode, such as `forDrills` or `isSettings`, only switches behaviours.

Making it generic has gone wrong when the new parameter only switches between two behaviours, when options pile up, or when the callers become harder to follow. That usually means step 3 or 4. Similar lines alone are not a duplicate.
