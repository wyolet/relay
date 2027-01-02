# Tests

## Blocks

- A test fails when the code it names is broken. It checks a result, not that a line ran.
- It waits for a state, not for time. A time in it is a limit far above what a slow machine needs, or a fake clock.
- Everything it starts has ended before it does, and what the whole process shares is put back.

## Noted

- It sits at the lowest level that can catch the fault, and repeats no other test.
- It starts only the part it tests.
- Names and data in it are fixed and neutral.
