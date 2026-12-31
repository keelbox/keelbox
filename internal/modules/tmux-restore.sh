#!/bin/bash
# Managed by keelbox. Only the default server owns the saved layouts.
set -e
socket=/tmp/tmux-$UID/default
[[ -z $TMUX || ${TMUX%%,*} == "$socket" ]] || exit 1
server() { tmux display -p '#{socket_path},#{pid},0' 2>/dev/null; }
TMUX=$(server) || [[ $1 == kept || $1 == drop ]]
[[ -z $TMUX || ${TMUX%%,*} == "$socket" ]]
export TMUX

# Check the server again after waiting. A replacement may use the same path.
case $1 in
    kept|notice|restore) ;;
    *)
        exec 9<"$0"
        case $1 in
            start|drop) flock -w 18 9 ;;
            expire) flock -n 9 ;;
            manual)
                if ! flock -n 9; then
                    tmux display-message "A save or restore is still running."
                    exit 0
                fi ;;
            *) flock -w 1 9 ;;
        esac
        [[ $(server) == "$TMUX" ]] ;;
esac

scripts=$HOME/.tmux/plugins/tmux-resurrect/scripts
# Use Resurrect's lookup for @resurrect-dir, XDG and older boxes.
# shellcheck source=/dev/null
source "$scripts/helpers.sh"
dir=$(resurrect_dir)
last=$(last_resurrect_file)
shopt -s nullglob
copies() {
    kept=("$dir"/keelbox-kept-*)
    if [[ -f $dir/keelbox-kept ]]; then kept=("$dir/keelbox-kept" "${kept[@]}"); fi
}
copies
notice() {
    copies
    if (( ${#kept[@]} )); then
        local noun=layouts
        if (( ${#kept[@]} == 1 )); then noun=layout; fi
        tmux display-message -d 8000 "${#kept[@]} $noun kept. Retry Ctrl-b Ctrl-r."
    fi
}

# Timestamped names sort oldest first. Publish only complete copies.
keep() {
    local name tmp dest
    name=$(readlink "$last" || echo "$last")
    dest=$dir/keelbox-kept-${name##*/}
    [[ ! -f $dest ]] || return 0
    tmp=$(mktemp "$dir/.keelbox.XXXXXX") || return 1
    # A dangling last has no bytes to recover. Keep an empty marker.
    if [[ ! -e $last ]] || { [[ -f $last ]] && cp -- "$last" "$tmp" 2>/dev/null; }; then
        mv -T "$tmp" "$dest"
    elif [[ -f $last && ! -r $last ]]; then
        ln -LT "$last" "$dest"
    fi
    rm -f "$tmp"
    [[ -f $dest ]] || return 1
    copies
    if (( ${#kept[@]} > 5 )); then rm -f -- "${kept[@]:0:${#kept[@]}-5}"; fi
}

blocked() {
    [[ $(server) == "$TMUX" ]]
    tmux set -g @keelbox-ready 0 \; set -g @keelbox-copy-failed 1
    tmux display-message "Saves paused. Check the save directory."
    exit 1
}

# A hold with no attempt means the hook never ran. Once an attempt has
# started, expiry only protects its input. The lock rules out a live one.
recover() {
    local action=$1 file
    # Without search permission even an existing last looks absent.
    if [[ -d $dir && ( ! -x $dir || ! -r $dir ) ]]; then blocked; fi
    if [[ $action == manual && $ready != 0 && ${#kept[@]} != 0 ]]; then
        last=${kept[-1]}
    elif [[ ! -s $last || ! -r $last ]]; then
        for file in "$dir"/tmux_resurrect_*.txt; do
            if [[ -f $file && -s $file && -r $file ]]; then last=$file; fi
        done
    fi
    if [[ $ready == 0 && ( -n $(tmux show -gqv @keelbox-restoring) || -z $(tmux show -gqv @keelbox-decided) ) ]]; then
        action=keep
    elif [[ $ready == 0 ]] && ! tmux has-session 2>/dev/null; then
        tmux new-session -d -s main
    fi
    if [[ -e $last || -L $last ]]; then
        tmux set -g @keelbox-restoring 1
        local restored=0
        if [[ $action != keep ]] && timeout -k 1 15 "$0" restore "$last" "$action" >/dev/null 2>&1; then
            restored=1
        fi
        [[ $(server) == "$TMUX" ]]
        if (( restored )); then
            if [[ $last == "$dir"/keelbox-kept* ]]; then rm -f "$last"; fi
        elif [[ $last != "$dir"/keelbox-kept* ]] && ! keep; then
            blocked
        fi
    elif [[ $action == manual ]]; then
        tmux display-message "There is no saved layout to restore."
    fi
    [[ $(server) == "$TMUX" ]]
    notice
    tmux set -gu @keelbox-restoring \; set -gu @keelbox-copy-failed \; set -g @keelbox-ready 1
}

case $1 in
    kept) echo "${#kept[@]}"; exit ;;
    drop) rm -f -- "${kept[@]}"; exit ;;
    notice) notice; exit ;;
    restore) exec 9<&-; last=$2 ;; # Only timeout needs to inherit the lock.
    save|protect)
        ready=$(tmux show -gqv @keelbox-ready)
        if [[ -z $ready && -z $(tmux show -gqv @keelbox-decided) ]]; then
            recover keep
        fi
        if [[ $1 == protect ]]; then exit 0; fi
        if [[ $ready == 0 ]]; then
            tmux display-message "The restore is pending. Try Ctrl-b Ctrl-r."
            exit 1
        fi
        # Two saves in the same second make Resurrect delete its own last.
        if [[ -e $(resurrect_file_path) ]]; then sleep 1; fi
        [[ $(server) == "$TMUX" ]]
        tmux has-session
        "$scripts/save.sh" "${2:-}" 9<&-
        exit ;;
    start|expire|manual)
        ready=$(tmux show -gqv @keelbox-ready)
        if [[ $1 == expire ]]; then
            [[ $ready == 0 && $(tmux display -p '#{start_time}') == "$2" ]]
        fi
        if [[ $1 == manual || $ready == 0 ]]; then recover "$1"; fi
        exit ;;
    *) exit 2 ;;
esac

[[ -f $last && -r $last && -s $last ]]
# Only the original lone login shell is a candidate. Remember its id
# and pid even if a hook later changes which panes exist.
initial=$(tmux list-panes -a -F '#{pid}:#{pane_id}:#{pane_pid}')
action=$3
# Resurrect selects windows with switch-client, even on a detached server.
coproc { exec tmux -C attach -E -f no-output; }
while read -r event _ <&"${COPROC[0]}"; do
    if [[ $event == %session-changed ]]; then break; fi
done
[[ $event == %session-changed ]]

# A foreground shell can still have stopped or background jobs. Require
# a sleeping login shell alone in its terminal session, with no children.
idle() {
    local pid=${initial##*:} shell tty state children
    read -r shell tty state < <(tmux display -p -t "$1" \
        '#{b:default-shell} #{pane_tty} #{pid}:#{pane_id}:#{pane_pid}:#{pane_current_command}:#{pane_start_command}') || return 1
    [[ -n $shell && $state == "$initial:$shell:" ]] || return 1
    # A shell blocked in a plain read can look like a prompt to ps.
    [[ $(LC_ALL=C.UTF-8 LANGUAGE='' stty -a < "$tty") =~ [[:space:]]-icanon[[:space:]] ]] || return 1
    state=$(ps -ww -s "$pid" -o stat=,args=) || return 1
    [[ $state =~ ^Ss[+][[:space:]]+"-$shell"$ ]] || return 1
    children=$(cat "/proc/$pid/task/$pid/children") && [[ -z $children ]]
}

wait_idle() {
    local tries=$2
    until idle "$1"; do
        (( --tries )) || return 1
        sleep .05
    done
}

# Check after the pre-restore hook and again after the split. A new
# shell may still be running its profile when the start hook fires.
replace_idle() {
    local pane tries=1 check option start default new
    [[ $initial != *$'\n'* ]] || return 1
    pane=$(tmux display -p -t "$1:$2.$4" '#{pane_id}') || return 1
    [[ -n $pane && $initial == *":$pane:"* ]] || return 1
    start=$(tmux display -p -t "$pane" '#{pane_start_command}') || return 1
    default=$(tmux display -p -t "$pane" '#{default-command}') || return 1
    # Keeping tmux's own startup pane costs only the saved directory.
    # An explicit command or a busy pane on retry still blocks verification.
    # tmux prints the start command with its own quotes and backslashes.
    if [[ $action != start || ( -n $start && ${start//[\\\"\']/} != "${default//[\\\"\']/}" ) ]]; then
        tmux set -p -t "$pane" @keelbox-skipped "${initial##*:}" || return 1
    fi
    [[ -z $start ]] || return 1
    option=$(tmux show -gqv @resurrect-never-overwrite) || return 1
    [[ -z $option ]] || return 1
    if [[ $action == start ]]; then tries=100; fi
    wait_idle "$pane" "$tries" || return 1

    # Split without starting a process. If the resize wakes the shell,
    # we can discard the empty split without killing a new shell's jobs.
    new=$(tmux split-window -dIP -F '#{pane_id}' -t "$pane" -c "${3/#\~/$HOME}" </dev/null) || return 1
    check="#{==:#{pid}:#{pane_id}:#{pane_pid}:#{pane_current_command}:#{pane_start_command}:#{window_panes},$initial:#{b:default-shell}::2}"
    if ! wait_idle "$pane" 20 || [[ $(tmux if -F -t "$pane" "$check" "kill-pane -t $pane ; display -p replaced") != replaced ]]; then
        tmux if -F -t "$new" '#{==:#{pane_pid},0}' "kill-pane -t $new"
        return 1
    fi
    if is_restoring_pane_contents && pane_contents_file_exists "$1:$2.$4"; then
        tmux respawn-pane -t "$new" "$(pane_creation_command "$1" "$2" "$4")"
    else
        tmux respawn-pane -t "$new"
    fi
}

# Override the pinned script in this process alone. Its scratch restore
# also kills session 0 when absent from the save, so skip that clean-up.
cd "$scripts"
# Check both insertion points before running any of the patched script.
# shellcheck disable=SC2016
patched=$(awk '
    /^[[:space:]]*register_existing_pane "\$session_name" "\$window_number" "\$pane_index"$/ {
        panes++
        printf "replace_idle \"$session_name\" \"$window_number\" \"$dir\" \"$pane_index\" || "
    }
    /^main$/ {
        mains++
        print "last_resurrect_file() { echo \"$layout\"; }"
        print "never_ever_overwrite() { true; }"
    }
    { print }
    END { exit panes != 1 || mains != 1 || $0 != "main" }' restore.sh)
{
    declare -p initial action
    declare -f idle wait_idle replace_idle
    echo "$patched"
} | layout="$last" bash
# Resurrect can return success even when a pane failed to open.
tmux list-panes -a -f '#{!=:#{pane_pid},#{@keelbox-skipped}}' -F '#{session_name}:#{window_index}.#{pane_index}' |
    awk -F '\t' 'FILENAME == "-" { live[$0] = 1; sub(/:.*/, ""); sessions[$0] = 1; next }
        $1 == "grouped_session" && !($2 in sessions) { missing++ }
        $1 == "pane" { panes++; if (!(($2 ":" $3 "." $6) in live)) missing++ }
        END { exit !panes || missing }' - "$last"
