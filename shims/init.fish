# nixshell: fish config has run; prepend the dev PATH.
if set -q NIXSHELL_PATH[1]
    set -l _nixshell_paths (string split ":" -- $NIXSHELL_PATH)
    set -gx PATH $_nixshell_paths $PATH
    for _nixshell_dir in $_nixshell_paths
        if test -d "$_nixshell_dir"
            for _nixshell_cmd in $_nixshell_dir/*
                if test -e "$_nixshell_cmd"
                    functions -e (basename "$_nixshell_cmd")
                end
            end
        end
    end
    set -e _nixshell_paths _nixshell_dir _nixshell_cmd
end
set -e NIXSHELL_PATH
# Re-apply env vars set/changed by nix develop so they win over rc defaults.
if set -q NIXSHELL_KEEP_ENV_FILE
    if test -f "$NIXSHELL_KEEP_ENV_FILE"
        source "$NIXSHELL_KEEP_ENV_FILE"
        rm -f "$NIXSHELL_KEEP_ENV_FILE" 2>/dev/null
    end
end
set -e NIXSHELL_KEEP_ENV_FILE
