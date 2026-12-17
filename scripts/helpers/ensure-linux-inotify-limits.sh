#!/usr/bin/env bash
# Best-effort raise of Linux inotify limits for Kind.
# Sourced by setup-kind-local-cluster.sh and multicluster-common.sh
# (not executed directly). Warn and continue if sudo is unavailable.

ensure_linux_inotify_limits() {
    if [ "$(uname)" != "Linux" ]; then
        return 0
    fi

    local watches_required=524288
    local instances_required=512
    local watches_current instances_current
    watches_current=$(cat /proc/sys/fs/inotify/max_user_watches 2>/dev/null || echo 0)
    instances_current=$(cat /proc/sys/fs/inotify/max_user_instances 2>/dev/null || echo 0)

    if [ "${watches_current}" -ge "${watches_required}" ] \
        && [ "${instances_current}" -ge "${instances_required}" ]; then
        echo "inotify limits already sufficient (watches=${watches_current}, instances=${instances_current})."
        return 0
    fi

    echo "Increasing inotify limits for Kind..."
    echo "  Current:  max_user_watches=${watches_current}, max_user_instances=${instances_current}"
    echo "  Required: max_user_watches=${watches_required}, max_user_instances=${instances_required}"
    echo ""
    echo "Attempting to raise inotify limits via sudo (may prompt for a password)."
    echo "To set them yourself:"
    echo "  sudo sysctl fs.inotify.max_user_watches=${watches_required}"
    echo "  sudo sysctl fs.inotify.max_user_instances=${instances_required}"
    echo ""
    # Prefer password-less sudo (-n); fall back to interactive sudo when a TTY
    # is available. Kind often still works if the raise fails.
    if sudo -n sysctl fs.inotify.max_user_watches="${watches_required}" 2>/dev/null \
        && sudo -n sysctl fs.inotify.max_user_instances="${instances_required}" 2>/dev/null; then
        :
    elif [ -t 0 ] && sudo sysctl fs.inotify.max_user_watches="${watches_required}" \
        && sudo sysctl fs.inotify.max_user_instances="${instances_required}"; then
        :
    else
        echo "WARNING: Could not raise inotify limits (sudo unavailable)."
        echo "         Continuing with watches=${watches_current}, instances=${instances_current}."
    fi
}
