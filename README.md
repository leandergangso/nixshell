# nixshell

`nix develop` replacement, that drops you back into your own shell.

```sh
nixshell [devShell]   # -h: help, -v: version
```

Use it when you want a Nix dev environment without losing your aliases, prompt, and customizations.

Only bash, zsh, and fish are fully supported: they load your usual interactive rc files (`.bashrc`, `.zshenv`/`.zshrc`, `config.fish`), then re-apply the Nix dev environment so it takes precedence over rc defaults (PATH, tools, and env vars). Other shells run inside the Nix dev environment with PATH/env applied, but without rc-hook integration.

## Run or Install

Run directly like so:

```sh
go run github.com/leandergangso/nixshell@latest [devShell]
```

Install with go:

```sh
go install github.com/leandergangso/nixshell@latest
```

Download from [releases](https://github.com/leandergangso/nixshell/releases).

## Prompt icon

Bash example, adapt to your own needs.

```bash
NIXSHELL_ICON=${NIXSHELL_ICON-$'\uf313'}
nixshell_prompt_icon() { [[ -z ${IN_NIX_SHELL-} ]] || printf '%s ' "$NIXSHELL_ICON"; }
shopt -s promptvars
PS1='$(nixshell_prompt_icon) '"$PS1"
```
