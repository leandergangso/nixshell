# nixshell: fish config has run; prepend the dev PATH.
if set -q NIXSHELL_PATH[1]
    set -gx PATH $NIXSHELL_PATH $PATH
    for _nixshell_dir in $NIXSHELL_PATH
        if test -d "$_nixshell_dir"
            for _nixshell_cmd in "$_nixshell_dir"/*
                if test -e "$_nixshell_cmd"
                    functions -e (basename "$_nixshell_cmd")
                end
            end
        end
    end
    set -e _nixshell_dir _nixshell_cmd
end
set -e NIXSHELL_PATH
