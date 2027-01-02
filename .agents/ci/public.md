# What others build on

The modules and schemas here are used outside this repository, by code nobody here can change.

## Blocks

- A name, a type or a default that was released keeps its meaning. What replaces it stands beside it first.
- A new exported name is needed by somebody outside. The rest stays unexported.
- It says nothing about the server behind it: no import, no name, no assumption.

## Noted

- An exported name says in its comment what a caller may rely on.
- The simple use stays simple: a new option has a default that changes nothing.
