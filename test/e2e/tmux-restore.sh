#!/bin/bash
# Use the installed config and pinned plugin, with a private home and socket.
set -eE
mode=${1:?Choose a restore test.}
agent=$HOME
d=$(mktemp -d)
unset TMUX TMUX_PANE XDG_DATA_HOME XDG_CONFIG_HOME
export HOME=$d TMUX_TMPDIR=$d
helper=$d/.config/tmux/keelbox-restore
plugin=$d/.tmux/plugins/tmux-resurrect
unit=kb-restore-${d##*/}.service
cleanup() {
    if [[ $mode == unit ]]; then systemctl --user stop "$unit" || true; fi
    tmux kill-server 2>/dev/null || true
    tmux -S "$d/other" kill-server 2>/dev/null || true
    rm -rf "$d"
}
trap cleanup EXIT
trap 'echo "Failed $mode at line $LINENO" >&2' ERR
mkdir -p "$d/.config/tmux" "$d/.tmux/plugins"
ln -s "$agent/.tmux/plugins/tmux-resurrect" "$plugin"
cp "$agent/.config/tmux/keelbox-restore" "$helper"
sed "s|$agent/|$d/|g" "$agent/.config/tmux/keelbox.conf" > "$d/managed"

# Seed a real layout once. Each run gets its own last, so saves in the
# same second cannot collide with the original.
printf 'set -g @keelbox-decided 1\nsource-file %s/managed\n' "$d" > "$d/.tmux.conf"
tmux new-session -d -s main
tmux set-option -g @keelbox-decided 1 \; source-file "$d/managed"
test -z "$(tmux show -gqv @keelbox-ready)"
tmux set -g @resurrect-dir "$d"
tmux new-session -d -s kb-restore -c /tmp
tmux new-window -d -t kb-restore -n second -c /tmp
if [[ $mode == small ]]; then
    for _ in 1 2 3; do tmux split-window -h -t kb-restore:second; done
fi
"$plugin/scripts/save.sh" quiet
mv "$(readlink -f "$d/last")" "$d/original"
tmux kill-server

start() {
    tmux has-session 2>/dev/null || tmux new-session -d -s main || tmux has-session
}
attach() {
    # A real attached client, kept open until the server stops.
    TERM=xterm-256color script -qc 'tmux new-session -A -s main' /dev/null < "$d/in" > "$d/out" &
}
ready() {
    for _ in {1..450}; do
        if [[ $(tmux show -gqv @keelbox-ready 2>/dev/null) == 1 ]]; then return; fi
        sleep .05
    done
    tmux list-sessions
    return 1
}
restored() {
    test "$(tmux list-windows -t kb-restore | wc -l)" = 2
    test "$(tmux display -p -t kb-restore:second '#{pane_current_path}')" = /tmp
}
retry() {
    tmux list-keys -T prefix C-r | grep -F "run-shell \"$helper manual\""
    tmux run-shell "$helper manual"
    test "$(tmux show -gqv @keelbox-ready)" = 1
}
save() {
    tmux new-session -d -s fresh
    "$plugin/scripts/save.sh" quiet
    grep -q fresh "$d/last"
}

mkfifo "$d/in"
exec 3<>"$d/in"
if [[ $mode == other ]]; then tmux -S "$d/other" -f /dev/null new-session -d -s other; fi
if [[ $mode == killed ]]; then
    # shellcheck disable=SC2016
    sed -i '2i if [[ $1 == start ]]; then touch "$HOME/killed"; kill -KILL $$; fi' "$helper"
fi
run() {
    local order=$1 offset=$2
    echo "$mode $order $offset"
    ln -sfn original "$d/last"
    : > "$d/attempts"
    {
        if [[ $mode == race ]]; then echo 'run-shell "sleep .2"'; fi
        echo "set -g @resurrect-save F7"
        echo "set -g @resurrect-restore F8"
        echo "source-file $d/managed"
        if [[ $mode == race ]]; then echo 'run-shell "sleep .4"'; fi
        if [[ $mode == slow ]]; then echo 'run-shell "sleep 12"'; fi
        # The helper must see these settings after the slow line.
        echo "set -g @resurrect-dir $d"
        echo "set -g @resurrect-hook-pre-restore-all 'echo restore >> $d/attempts'"
        case $mode in
            partial) echo "set -g @resurrect-hook-post-restore-all 'tmux kill-session -t kb-restore'" ;;
            timeout) echo "set -g @resurrect-hook-pre-restore-all 'echo restore >> $d/attempts; sleep 60'" ;;
            small) echo 'set -g default-size 80x3' ;;
        esac
    } > "$d/.tmux.conf"
    case $mode in
        empty) : > "$d/original" ;;
        unreadable) chmod 000 "$d/original" ;;
    esac
    case $order in
        unit)
            systemd-run --user --unit="$unit" --property=Type=oneshot --property=RemainAfterExit=yes \
                --setenv=HOME="$d" --setenv=TMUX_TMPDIR="$d" tmux new-session -d -s main
            ready
            tmux kill-server
            systemctl --user is-active --quiet "$unit"
            : > "$d/attempts"
            attach ;;
        crash)
            start
            ready
            tmux kill-server
            : > "$d/attempts"
            attach ;;
        first) attach; sleep "$offset"; start ;;
        second) start & sleep "$offset"; attach ;;
        *) start ;;
    esac
    if [[ $mode == killed ]]; then
        for _ in {1..100}; do [[ ! -e $d/killed ]] || break; sleep .05; done
        test -e "$d/killed"
        test "$(tmux show -gqv @keelbox-ready)" = 0
        "$helper" expire "$(tmux display -p '#{start_time}')"
    fi
    ready
    if tmux list-keys -T prefix | grep -E ' F[78] .*scripts/(save|restore).sh'; then return 1; fi
    case $mode in
        manual-timeout)
            tmux set -g @resurrect-hook-pre-restore-all 'sleep 60'
            retry
            cmp "$d/original" "$d/keelbox-kept"
            save
            tmux set -gu @resurrect-hook-pre-restore-all
            retry ;;
        partial|small|timeout|killed|empty|unreadable)
            if [[ $mode == unreadable ]]; then chmod 600 "$d/original"; fi
            cmp "$d/original" "$d/keelbox-kept"
            "$helper" kept
            save
            cmp "$d/original" "$d/keelbox-kept"
            case $mode in
                small|empty)
                    if [[ $mode == small ]]; then tmux kill-session -t kb-restore; fi
                    retry
                    cmp "$d/original" "$d/keelbox-kept"
                    "$helper" drop
                    test ! -e "$d/keelbox-kept"
                    return ;;
                partial)
                    # A second failed start has only the new, poorer save.
                    sed -i "s/kill-session -t kb-restore/kill-session -t fresh/" "$d/.tmux.conf"
                    tmux kill-server
                    start
                    ready
                    cmp "$d/original" "$d/keelbox-kept"
                    attach
                    for _ in {1..100}; do grep -q 'Ctrl-b Ctrl-r' "$d/out" && break; sleep .05; done
                    grep -q 'keelbox-restore drop' "$d/out"
                    tmux set -g @resurrect-hook-post-restore-all "tmux kill-session -t kb-restore"
                    retry
                    cmp "$d/original" "$d/keelbox-kept"
                    tmux set -gu @resurrect-hook-post-restore-all ;;
                timeout) tmux set -gu @resurrect-hook-pre-restore-all ;;
            esac
            retry
            grep -q fresh "$d/last" ;;
        *)
            tmux source-file "$d/managed"
            test "$(wc -l < "$d/attempts")" = 1
            if [[ $mode == other ]]; then tmux -S "$d/other" has-session -t other; fi
            if [[ $mode == manual ]]; then
                tmux kill-session -t kb-restore
                "$helper" manual
            fi ;;
    esac
    restored
    if [[ $mode == race || $mode == crash || $mode == unit ]]; then
        tmux list-clients -F '#{client_tty}' | grep -q /dev/
    fi
    test ! -e "$d/keelbox-kept"
}
if [[ $mode == race ]]; then
    for order in first second; do
        for offset in .03 .06 .1 .3; do
            run "$order" "$offset"
            tmux kill-server
            wait
        done
    done
else
    run "$mode" 0
fi
