#!/bin/bash
# Use the installed config and pinned plugin, with a private home and socket.
set -eE
mode=${1:?Choose a restore test.}
agent=$HOME
private=$2
unset TMUX TMUX_PANE TMUX_TMPDIR XDG_DATA_HOME XDG_CONFIG_HOME
if [[ $mode != tmpdir ]]; then
    [[ $private == "$HOME"/kb-restore.* && /tmp -ef $private ]] || exit 1
fi
d=$(mktemp -d)
export HOME=$d
if [[ $mode == tmpdir ]]; then export TMUX_TMPDIR=$d; fi
helper=$d/.config/tmux/keelbox-restore
plugin=$d/.tmux/plugins/tmux-resurrect
unit=kb-restore-${d##*/}.service
# A new client can still reach a dying server after kill-server returns.
stop_server() {
    local pid
    pid=$(tmux "$@" display -p '#{pid}') || return 1
    tmux "$@" kill-server
    for _ in {1..250}; do
        if ! kill -0 "$pid" 2>/dev/null; then return 0; fi
        sleep .02
    done
    return 1
}
cleanup() {
    if [[ $mode == unit ]]; then systemctl --user stop "$unit" || true; fi
    chmod 700 "$d"
    if [[ -d $d/store ]]; then chmod 700 "$d/store"; fi
    stop_server -L t2 2>/dev/null || true
    stop_server 2>/dev/null || true
    stop_server -S "$d/default" 2>/dev/null || true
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
stop_server

start() {
    tmux has-session 2>/dev/null || tmux new-session -d -s main || tmux has-session
}
attach() {
    # A real attached client, kept open until the server stops.
    TERM=xterm-256color script -qc 'stty cols 38 rows 24; tmux new-session -A -s main' /dev/null < "$d/in" > "$d/out" &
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
    "$helper" save quiet
    grep -q fresh "$d/last"
}

mkfifo "$d/in"
exec 3<>"$d/in"
expire() {
    "$helper" expire "$(tmux display -p '#{start_time}')"
}
count() {
    test "$("$helper" kept)" = "$1"
}
attempted() {
    for _ in {1..100}; do [[ ! -s $d/attempts ]] || return 0; sleep .05; done
    return 1
}
other() {
    local other
    local -a client=(tmux "$@")
    other=$("${client[@]}" display -p '#{socket_path},#{pid},0')
    test -z "$("${client[@]}" show -gqv @keelbox-ready)"
    test -z "$("${client[@]}" show -gqv @keelbox-decided)"
    if "${client[@]}" list-keys | grep -q 'tmux/keelbox-restore'; then return 1; fi
    if "${client[@]}" show-hooks -g | grep -q 'tmux/keelbox-restore'; then return 1; fi
    for op in save start manual notice drop; do
        if TMUX=$other "$helper" "$op"; then return 1; fi
    done
    test "$("${client[@]}" list-sessions -F '#S')" = main
    test "$("${client[@]}" display -p '#{pane_start_command}')" = '"sleep 301"'
    test "$("${client[@]}" display -p '#{pane_current_command}')" = sleep
    test "$(readlink "$d/last")" = original
    cmp "$d/original" "$d/last"
}

if [[ $mode == killed ]]; then
    # shellcheck disable=SC2016
    sed -i '/tmux set -g @keelbox-restoring 1/a\            if [[ $1 == start ]]; then touch "$HOME/killed"; kill -KILL $$; fi' "$helper"
fi
run() {
    local order=$1 offset=$2 newer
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
            replaced|held|sessionless|busy-expire)
                echo "set-hook -g session-created 'set -g @mine 1'"
                echo "set -s exit-empty off" ;;
            restart|busy) echo "set -g @resurrect-hook-pre-restore-all 'echo restore >> $d/attempts; sleep 2'" ;;
            inaccessible) echo "set -g @resurrect-dir $d/store" ;;
            invalid|stop) echo '}' ;;
            partial|blocked|busy-manual) echo "set -g @resurrect-hook-post-restore-all 'tmux kill-session -t kb-restore'" ;;
            timeout) echo "set -g @resurrect-hook-pre-restore-all 'echo restore >> $d/attempts; sleep 60'" ;;
            default-command) echo "set -g default-command '$order'" ;;
            default-shell) echo "set -g default-shell $order" ;;
            small) echo 'set -g default-size 80x3' ;;
        esac
    } > "$d/.tmux.conf"
    case $mode in
        exec-shell|helper)
            echo '. ~/.bashrc' > "$d/.bash_profile"
            if [[ $mode == exec-shell ]]; then
                echo 'exec sh' > "$d/.bashrc"
            else
                rm -f "$d/%0.job"
                # shellcheck disable=SC2016
                echo 'sleep 301 & echo $! > "$HOME/$TMUX_PANE.job"' > "$d/.bashrc"
            fi ;;
        only-empty) : > "$d/original" ;;
        only-unreadable) chmod 000 "$d/original" ;;
        empty|unreadable)
            echo broken > "$d/tmux_resurrect_20000101T000001.txt"
            cp "$d/original" "$d/tmux_resurrect_20000101T000002.txt"
            : > "$d/tmux_resurrect_20000101T000003.txt"
            if [[ $mode == empty ]]; then : > "$d/original"; else chmod 000 "$d/original"; fi ;;
        inaccessible)
            mkdir "$d/store"
            cp "$d/original" "$d/store/last"
            chmod 000 "$d/store" ;;
        blocked) chmod 500 "$d" ;;
        invalid|stop)
            local dir=$d/.local/share/tmux/resurrect
            mkdir -p "$dir"
            cp "$d/original" "$dir/original"
            ln -s original "$dir/last"
            start
            test -z "$(tmux show -gqv @keelbox-decided)$(tmux show -gqv @keelbox-ready)"
            tmux new-session -d -s fresh
            if [[ $mode == stop ]]; then
                "$helper" save quiet
            else
                tmux run-shell "'$helper' save quiet"
            fi
            cmp "$d/original" "$dir/keelbox-kept-original"
            grep -q fresh "$dir/last"
            "$helper" save quiet
            count 1
            return ;;
        mark)
            tmux -f /dev/null new-session -d -s main 'sleep 301'
            tmux set -g @resurrect-dir "$d"
            "$helper" protect
            tmux set-option -g @keelbox-decided 1
            tmux source-file "$d/managed"
            tmux new-session -d -s fresh
            "$helper" save quiet
            cmp "$d/original" "$d/keelbox-kept-original"
            test "$(tmux display -p -t main '#{pane_current_command}')" = sleep
            return ;;
        limit)
            tmux -f /dev/null new-session -d -s main
            tmux set -g @resurrect-dir "$d"
            for n in 1 2 3 4 5 6 6; do
                cp "$d/original" "$d/tmux_resurrect_20000101T00000$n.txt"
                ln -sfn "tmux_resurrect_20000101T00000$n.txt" "$d/last"
                tmux set -gu @keelbox-ready
                "$helper" protect
            done
            count 5
            test ! -e "$d/keelbox-kept-tmux_resurrect_20000101T000001.txt"
            "$helper" drop
            count 0
            return ;;
    esac
    case $order in
        tmpdir)
            tmux new-session -d -s main 'sleep 301'
            other
            if "$helper" save quiet; then return 1; fi
            test ! -s "$d/attempts"
            test "$(readlink "$d/last")" = original
            return ;;
        busy-start|busy-manual|busy-expire)
            local pane
            case $mode in
                busy-start) tmux new-session -d -s main 'sleep 301' ;;
                busy-manual)
                    start
                    ready
                    count 1
                    tmux set -gu @resurrect-hook-post-restore-all
                    attach
                    for _ in {1..100}; do grep -q 'Ctrl-b Ctrl-r' "$d/out" && break; sleep .05; done
                    grep -q '1 layout kept. Retry Ctrl-b Ctrl-r' "$d/out"
                    tmux send-keys -t main 'sleep 301' Enter ;;
                busy-expire)
                    start
                    # A cleared screen can fool the welcome hook too.
                    # shellcheck disable=SC2016
                    tmux send-keys -t main 'sleep 301 & echo $! > "$HOME/job"; clear' Enter
                    for _ in {1..100}; do
                        [[ -s $d/job && $(tmux display -p '#{pane_current_command}:#{cursor_y}') == bash:0 ]] && break
                        sleep .02
                    done
                    test -s "$d/job"
                    test "$(tmux display -p '#{pane_current_command}:#{cursor_y}')" = bash:0
                    tmux set -F -t main @keelbox-welcome 'retry#{pane_id}' ;;
            esac
            if [[ $mode != busy-expire ]]; then
                for _ in {1..100}; do
                    [[ $(tmux display -p -t main '#{pane_current_command}') == sleep ]] && break
                    sleep .02
                done
                test "$(tmux display -p -t main '#{pane_current_command}')" = sleep
            fi
            pane=$(tmux display -p -t main '#{pane_id}:#{pane_pid}')
            case $mode in
                busy-manual) retry ;;
                busy-expire) expire ;;
            esac
            ready
            restored
            test "$(tmux display -p -t main '#{pane_id}:#{pane_pid}')" = "$pane"
            if [[ $mode == busy-expire ]]; then
                test "$(ps -p "$(cat "$d/job")" -o comm=)" = sleep
            else
                test "$(tmux display -p -t main '#{pane_current_command}')" = sleep
            fi
            count 1
            retry
            count 1
            cmp "$d/original" "$d/keelbox-kept-original"
            return ;;
        other)
            tmux -S "$d/default" new-session -d -s main 'sleep 301'
            start ;;
        together)
            tmux -L t2 new-session -d -s main 'sleep 301' &
            local pid=$!
            start
            wait "$pid" ;;
        sessionless)
            start
            tmux kill-session -t main
            test -z "$(tmux list-sessions)"
            expire ;;
        replaced) start; expire ;;
        held) start; retry ;;
        busy)
            start
            attempted
            if expire; then return 1; fi
            attach
            for _ in {1..50}; do tmux list-clients -F '#{client_tty}' | grep -q /dev/ && break; sleep .02; done
            tmux run-shell "$helper manual"
            for _ in {1..50}; do grep -q 'still running' "$d/out" && break; sleep .02; done
            grep -q 'still running' "$d/out"
            test "$(tmux show -gqv @keelbox-ready)" = 0
            count 0 ;;
        restart)
            start
            attempted
            stop_server
            : > "$d/attempts"
            start ;;
        inaccessible|blocked)
            start
            for _ in {1..100}; do [[ $(tmux show -gqv @keelbox-copy-failed) != 1 ]] || break; sleep .05; done
            test "$(tmux show -gqv @keelbox-copy-failed)" = 1
            if expire || "$helper" save quiet; then return 1; fi
            test "$(tmux show -gqv @keelbox-ready)" = 0
            if [[ $mode == inaccessible ]]; then
                chmod 700 "$d/store"
                expire
                test -z "$(tmux show -gqv @keelbox-copy-failed)"
            else
                chmod 700 "$d"
                expire
                test -z "$(tmux show -gqv @keelbox-copy-failed)"
                save
                cmp "$d/original" "$d/keelbox-kept-original"
                return
            fi ;;
        unit)
            systemd-run --user --unit="$unit" --property=Type=oneshot --property=RemainAfterExit=yes \
                --setenv=HOME="$d" bwrap --dev-bind / / --bind "$private" /tmp -- \
                env -u TMUX -u TMUX_TMPDIR tmux new-session -d -s main
            ready
            stop_server
            systemctl --user is-active --quiet "$unit"
            : > "$d/attempts"
            attach ;;
        crash)
            start
            ready
            stop_server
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
        expire
    fi
    ready
    if tmux list-keys -T prefix | grep -E ' F[78] .*scripts/(save|restore).sh'; then return 1; fi
    case $mode in
        manual-timeout)
            tmux set -g @resurrect-hook-pre-restore-all 'sleep 60'
            retry
            cmp "$d/original" "$d/keelbox-kept-original"
            save
            tmux set -gu @resurrect-hook-pre-restore-all
            retry ;;
        partial|small|timeout|killed|only-empty|only-unreadable)
            if [[ $mode == only-unreadable ]]; then chmod 600 "$d/original"; fi
            cmp "$d/original" "$d/keelbox-kept-original"
            count 1
            save
            cmp "$d/original" "$d/keelbox-kept-original"
            case $mode in
                small|only-empty)
                    if [[ $mode == small ]]; then tmux kill-session -t kb-restore; fi
                    retry
                    cmp "$d/original" "$d/keelbox-kept-original"
                    "$helper" drop
                    test ! -e "$d/keelbox-kept-original"
                    return ;;
                partial)
                    # The second failure must survive the next save too.
                    newer=$d/keelbox-kept-$(readlink "$d/last")
                    sed -i "s/kill-session -t kb-restore/kill-session -t fresh/" "$d/.tmux.conf"
                    stop_server
                    start
                    ready
                    cmp "$d/original" "$d/keelbox-kept-original"
                    count 2
                    cmp "$d/last" "$newer"
                    "$helper" save quiet
                    grep -q fresh "$newer"
                    attach
                    for _ in {1..100}; do grep -q 'Ctrl-b Ctrl-r' "$d/out" && break; sleep .05; done
                    grep -q '2 layouts kept. Retry Ctrl-b Ctrl-r' "$d/out"
                    retry
                    count 2
                    tmux set -gu @resurrect-hook-post-restore-all
                    retry
                    tmux has-session -t fresh
                    count 1
                    cmp "$d/original" "$d/keelbox-kept-original"
                    retry
                    restored
                    count 0
                    return ;;
                timeout) tmux set -gu @resurrect-hook-pre-restore-all ;;
            esac
            retry
            grep -q fresh "$d/last" ;;
        *)
            tmux source-file "$d/managed"
            test "$(wc -l < "$d/attempts")" = 1
            case $mode in
                other) other -S "$d/default" ;;
                together) other -L t2 ;;
            esac
            if [[ $mode == manual ]]; then
                tmux kill-session -t kb-restore
                "$helper" manual
            fi ;;
    esac
    restored
    case $mode in
        default-command|default-shell|exec-shell|helper)
            test "$(tmux display -p -t main '#{window_panes}')" = 1
            case $mode in
                exec-shell) test "$(tmux display -p -t main '#{pane_current_command}')" = sh ;;
                helper) test "$(ps -p "$(cat "$d/%0.job")" -o comm=)" = sleep ;;
            esac ;;
    esac
    if [[ $mode == race || $mode == crash || $mode == unit ]]; then
        tmux list-clients -F '#{client_tty}' | grep -q /dev/
    fi
    count 0
}
twice() {
    run "$1" 0
    stop_server
    run "$1" 0
    stop_server
}
if [[ $mode == race ]]; then
    for order in first second; do
        for offset in .03 .06 .1 .3; do
            run "$order" "$offset"
            stop_server
            wait
        done
    done
elif [[ $mode == default-command ]]; then
    # tmux expands SHELL itself, and prints this form with backslashes.
    # shellcheck disable=SC2016
    for command in "$SHELL" "exec bash" "bash -l" 'exec "$SHELL" -l'; do twice "$command"; done
elif [[ $mode == default-shell ]]; then
    for shell in bash fish zsh; do
        if path=$(command -v "$shell"); then twice "$path"; fi
    done
elif [[ $mode == exec-shell || $mode == helper ]]; then
    twice "$mode"
else
    run "$mode" 0
fi
