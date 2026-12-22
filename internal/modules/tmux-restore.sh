#!/bin/bash
# Managed by keelbox. The server restores last once. Ctrl-b Ctrl-r retries.
set -e
scripts=$HOME/.tmux/plugins/tmux-resurrect/scripts
# Resurrect takes its socket from TMUX, including outside a pane.
TMUX=$(tmux display -p '#{socket_path},#{pid},0' 2>/dev/null) || [[ $1 == kept || $1 == drop ]]
export TMUX
# Use Resurrect's lookup for @resurrect-dir, XDG and older boxes.
# shellcheck source=/dev/null
source "$scripts/helpers.sh"
last=$(last_resurrect_file)
kept=$(resurrect_dir)/keelbox-kept

notice() {
    if [[ -e $kept ]]; then
        tmux display-message -d 8000 "Layout kept. Retry with Ctrl-b Ctrl-r or run ~/.config/tmux/keelbox-restore drop"
    fi
}

# Publish only a complete copy. The first failure wins until a successful
# retry or an explicit drop. A hard link can preserve an unreadable file.
keep() {
    [[ ! -e $kept && ( -e $last || -L $last ) ]] || return 0
    local tmp
    tmp=$(mktemp "$kept.XXXXXX") || return 1
    if [[ -f $last ]] && cp -- "$last" "$tmp" 2>/dev/null; then
        ln -T "$tmp" "$kept"
    elif [[ -f $last ]]; then
        ln -LT "$last" "$kept"
    else
        # A dangling last has no bytes to recover. Keep an empty marker.
        ln -T "$tmp" "$kept"
    fi
    rm -f "$tmp"
    [[ -e $kept ]]
}

case $1 in
    kept) [[ -e $kept ]]; exit ;;
    drop) rm -f "$kept"; exit ;;
    notice) notice; exit ;;
    manual)
        [[ $(tmux show -gqv @keelbox-ready) != 0 ]] || exit 0
        if [[ -e $kept ]]; then last=$kept; fi ;;
    start|expire)
        [[ $(tmux show -gqv @keelbox-ready) == 0 ]] || exit 0
        [[ $1 == start || $(tmux display -p '#{start_time}') == "$2" ]] ;;
    restore) last=$2 ;;
    *) exit 2 ;;
esac

if [[ $1 != restore ]]; then
    if [[ -e $last || -L $last ]]; then
        tmux set -g @keelbox-restoring 1
        if [[ $1 != expire ]] && flock -n -o "$0" timeout -k 1 15 "$0" restore "$last" >/dev/null 2>&1; then
            if [[ $last == "$kept" ]]; then rm -f "$kept"; fi
        else
            keep || tmux display-message "Could not keep the layout. Check the save directory."
        fi
    fi
    # An old helper must not release a replacement server's hold.
    [[ $(tmux display -p '#{socket_path},#{pid},0') == "$TMUX" ]]
    tmux set -gu @keelbox-restoring
    if [[ $1 != manual ]]; then tmux set -g @keelbox-ready 1; fi
    notice
    exit 0
fi

[[ -f $last && -r $last && -s $last ]]
# Resurrect replaces a lone pane. Its original id is no proof of success.
filter=1
panes=$(tmux list-panes -a -F '#{pane_id}')
if [[ $panes != *$'\n'* && -z $(tmux show -gqv @resurrect-never-overwrite) ]]; then
    filter="#{!=:#{pane_id},$panes}"
fi
# Resurrect selects windows with switch-client, even on a detached server.
coproc { exec tmux -C attach -E -f no-output; }
while read -r event _ <&"${COPROC[0]}"; do
    if [[ $event == %session-changed ]]; then break; fi
done
[[ $event == %session-changed ]]

if [[ $last == "$kept" ]]; then
    # The pinned plugin has no file argument. Override its lookup just
    # in this process, leaving last and concurrent saves alone.
    cd "$scripts"
    # shellcheck disable=SC2016
    sed '/^main$/i last_resurrect_file() { echo "$kept"; }' restore.sh | kept="$kept" bash
else
    "$scripts/restore.sh"
fi
# Resurrect can return success even when a pane failed to open.
tmux list-panes -a -f "$filter" -F '#{session_name}:#{window_index}.#{pane_index}' |
    awk -F '\t' 'FILENAME == "-" { live[$0] = 1; sub(/:.*/, ""); sessions[$0] = 1; next }
        $1 == "grouped_session" && !($2 in sessions) { missing++ }
        $1 == "pane" { panes++; if (!(($2 ":" $3 "." $6) in live)) missing++ }
        END { exit !panes || missing }' - "$last"
