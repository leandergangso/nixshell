# Note: transferring bash functions and aliases

## Context

`nixshell` runs the devShell's `shellHook` in bash, then `exec`s the user's
shell (bash, zsh, or fish). Only the process environment crosses that boundary:

- Exported env vars survive.
- `PATH` is handled explicitly via `NIXSHELL_PATH`.
- Non-exported shell variables do not survive.
- Aliases never survive (they are not exportable).
- Functions do not survive. Bash's `export -f` writes `BASH_FUNC_name%%` into
  the environment, but zsh and fish ignore it.

So functions and aliases defined by a shellHook are silently lost when the
user's shell is not bash. That is the gap this note is about.

## Idea

Re-create shellHook functions in the user's shell as wrappers that call bash:

```fish
function deactivate
    bash -c 'source /tmp/nixshell-funcs; deactivate "$@"' nixshell $argv
end
```

Conceptually: "call the bash function through bash".

## Verdict

Viable for a subset, not as a general feature. The wrapper model is correct for
command-like functions and silently wrong for stateful ones.

### Works

Functions that behave like external commands:

```bash
serve() { python -m http.server "$@"; }
migrate() { alembic upgrade head; }
```

Bash semantics (arrays, `[[ ]]`, etc.) are preserved because the body still
runs in bash. Composition works if the whole function dump is sourced, so one
bridged function can call another.

Simple aliases (`alias ll='ls -l'`) can be re-emitted natively in zsh, or as
`alias`-created functions in fish.

### Does not work

Anything that mutates the current shell:

- `cd`-style functions
- `export` / `unset` wrappers
- `deactivate` from a Python venv
- `setopt` / `shopt` / `set -x` / `umask`
- functions that define new functions or aliases
- interactive setup (fzf widgets, readline bindings, ssh-agent, nvm)

A child process cannot change its parent's state. For example:

```console
$ bash -c 'export FOO=bar; g(){ unset FOO; }; export -f g; bash -c "g"; echo parent=$FOO'
parent=bar
```

The `deactivate` example is the clearest failure: the wrapper unsets
`VIRTUAL_ENV` and fixes `PATH` inside the child bash, exits 0, and the parent
shell still has the venv environment. It looks like it worked but did not.

Ways around it would be translating the function into the target shell, or
having the child print commands and `eval` them in the parent. Both are fragile
and still cannot reproduce aliases, shell options, or new function definitions.

## Design sketch, if implemented

1. Opt-in, not default. Transfer only functions the hook explicitly
   `export -f`'d, or gate on an env var such as `NIXSHELL_BRIDGE_FUNCS`.
   Otherwise all of stdenv's `runHook`, `unpackPhase`, `genericBuild`, etc.
   would land in the user's interactive shell.
2. Capture at handoff in `launchScript`:
   - `declare -f <name>` into a single `functions.bash` file.
   - `alias -p` for aliases.
3. Generate native shims in the target shell that run:
   `bash --noprofile --norc -c 'source functions.bash; name "$@"'`.
4. Document the limitation loudly: only stateless commands work; `cd`,
   `export`, and venv activation will not affect the caller's shell.
5. Decide the collision policy. The current shims already remove user
   aliases/functions whose names match dev PATH commands, so "dev wins" is the
   consistent choice.
6. Consider a simpler escape hatch instead: a `nixshell-bash <cmd>` helper, or
   keeping a bash subshell open. Honest and composable, with no false promises.

## Recommendation

Add a scoped, opt-in bridge for stateless functions and simple aliases. Do not
advertise general "bash functions and aliases transfer". The model is sound
where it applies and silently wrong where it does not, so the feature needs
clear boundaries and documentation.

For `deactivate` specifically, do not wrap it. Realistic options:

- Use direnv's `layout python`, which has per-shell implementations.
- Put `deactivate` in a shell-agnostic script on `PATH`.
- Define a native `deactivate` in the user's own zsh/fish rc.
- Accept the env-diff trick (child prints `unset`/`export`/`cd` to `eval`) if
  the fragility is acceptable. Probably not worth it.

## TODO

- [ ] Decide whether to implement the opt-in bridge at all.
- [ ] If yes, pick the opt-in mechanism (`export -f` vs env var vs both).
- [ ] Filter stdenv functions from the dump.
- [ ] Add zsh and fish wrapper generation.
- [ ] Add a `nixshell-bash` escape hatch as the low-risk alternative.
- [ ] Document limitations in the README.
