#!/usr/bin/env bash
#
# pVPN uninstaller — removes binaries, systemd unit, and pvpn group.
# Handles both installs done via install.sh and via `make install`
# (both land in /usr/local/bin and /etc/systemd/system).
#
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/YourDoritos/pVPN/main/uninstall.sh | sudo bash
#
# Purge user config and session data as well:
#   curl -fsSL https://raw.githubusercontent.com/YourDoritos/pVPN/main/uninstall.sh | sudo bash -s -- --purge
#
# The script is idempotent: running it twice, or on a system where pVPN
# was never installed, exits 0 with a "nothing to remove" summary.

set -euo pipefail

BINDIR="/usr/local/bin"
SERVICE_DIR="/etc/systemd/system"
GROUP="pvpn"

PURGE=0
for arg in "${@:-}"; do
    case "$arg" in
        --purge) PURGE=1 ;;
        "") : ;;
        *) printf 'unknown flag: %s\n' "$arg" >&2; exit 2 ;;
    esac
done

log()  { printf '\033[1;34m::\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m!!\033[0m %s\n' "$*" >&2; }
die()  { printf '\033[1;31m!!\033[0m %s\n' "$*" >&2; exit 1; }

# --- macOS -------------------------------------------------------------------
#
# Self-contained macOS uninstaller (launchd daemon). The Linux path further
# below is unaffected.

uninstall_macos() {
    local plist="/Library/LaunchDaemons/com.pvpn.pvpnd.plist"
    local support_dir="/Library/Application Support/pvpn"
    local log_dir="/Library/Logs/pvpn"
    local run_dir="/var/run/pvpn"
    local removed=0

    # Re-exec under sudo if not root
    if [ "${EUID:-$(id -u)}" -ne 0 ]; then
        log "Re-running under sudo..."
        if [ $PURGE -eq 1 ]; then
            exec sudo -E bash "$0" --purge
        else
            exec sudo -E bash "$0"
        fi
    fi

    if [ -e "$plist" ]; then
        log "Stopping pvpnd..."
        launchctl bootout system "$plist" 2>/dev/null \
            || launchctl unload -w "$plist" 2>/dev/null || true
        log "Removing $plist"
        rm -f "$plist"
        removed=1
    fi

    local bin
    for bin in pvpn pvpnd pvpnctl; do
        if [ -e "${BINDIR}/${bin}" ]; then
            log "Removing ${BINDIR}/${bin}"
            rm -f "${BINDIR}/${bin}"
            removed=1
        fi
    done

    if [ "$PURGE" -eq 1 ]; then
        log "Purging config, session data, and logs..."
        local d
        for d in "$support_dir" "$log_dir" "$run_dir"; do
            if [ -d "$d" ]; then
                log "Removing $d"
                rm -rf "$d"
            fi
        done
    fi

    echo ""
    if [ $removed -eq 0 ] && [ "$PURGE" -eq 0 ]; then
        log "Nothing to remove — pVPN does not appear to be installed."
        return 0
    fi

    printf '\033[1;32m✓\033[0m pVPN uninstalled.\n\n'
    if [ "$PURGE" -eq 0 ]; then
        cat <<MACOS_EOF
Config and session data (${support_dir}) and logs (${log_dir})
were preserved. To wipe them too, re-run with --purge:

  curl -fsSL https://raw.githubusercontent.com/YourDoritos/pVPN/main/uninstall.sh \\
    | sudo bash -s -- --purge
MACOS_EOF
    fi
}

if [ "$(uname -s)" = "Darwin" ]; then
    uninstall_macos
    exit $?
fi

# Refuse if pVPN was installed via AUR — let pacman handle removal.
if command -v pacman >/dev/null 2>&1 && pacman -Qi pvpn-go >/dev/null 2>&1; then
    die "pVPN was installed via the AUR (pvpn-go). Uninstall with: sudo pacman -Rns pvpn-go"
fi

# Re-exec under sudo if not root
if [ "${EUID:-$(id -u)}" -ne 0 ]; then
    log "Re-running under sudo..."
    if [ $PURGE -eq 1 ]; then
        exec sudo -E bash "$0" --purge
    else
        exec sudo -E bash "$0"
    fi
fi

removed_anything=0

# --- stop & disable service --------------------------------------------------

if command -v systemctl >/dev/null 2>&1; then
    if systemctl list-unit-files pvpnd.service >/dev/null 2>&1 \
       && systemctl list-unit-files pvpnd.service | grep -q '^pvpnd.service'; then
        log "Stopping and disabling pvpnd..."
        systemctl disable --now pvpnd 2>/dev/null || true
        removed_anything=1
    fi
    if systemctl list-unit-files pvpn-preboot-killswitch.service 2>/dev/null \
       | grep -q '^pvpn-preboot-killswitch.service'; then
        log "Disabling pvpn-preboot-killswitch..."
        systemctl disable pvpn-preboot-killswitch 2>/dev/null || true
        removed_anything=1
    fi
fi

# --- remove files ------------------------------------------------------------

for bin in pvpn pvpnd pvpnctl; do
    if [ -e "${BINDIR}/${bin}" ]; then
        log "Removing ${BINDIR}/${bin}"
        rm -f "${BINDIR}/${bin}"
        removed_anything=1
    fi
done

if [ -e "${SERVICE_DIR}/pvpnd.service" ]; then
    log "Removing ${SERVICE_DIR}/pvpnd.service"
    rm -f "${SERVICE_DIR}/pvpnd.service"
    removed_anything=1
fi

if [ -e "${SERVICE_DIR}/pvpn-preboot-killswitch.service" ]; then
    log "Removing ${SERVICE_DIR}/pvpn-preboot-killswitch.service"
    rm -f "${SERVICE_DIR}/pvpn-preboot-killswitch.service"
    removed_anything=1
fi

if [ -d "${SERVICE_DIR}/pvpnd.service.d" ]; then
    log "Removing ${SERVICE_DIR}/pvpnd.service.d"
    rm -rf "${SERVICE_DIR}/pvpnd.service.d"
    removed_anything=1
fi

if [ -d "${SERVICE_DIR}/systemd-time-wait-sync.service.d" ]; then
    # Only remove OUR drop-in, not the whole directory, in case some other
    # package or the admin has their own overrides there.
    if [ -e "${SERVICE_DIR}/systemd-time-wait-sync.service.d/pvpn-override.conf" ]; then
        log "Removing systemd-time-wait-sync pvpn-override drop-in"
        rm -f "${SERVICE_DIR}/systemd-time-wait-sync.service.d/pvpn-override.conf"
        rmdir --ignore-fail-on-non-empty "${SERVICE_DIR}/systemd-time-wait-sync.service.d" 2>/dev/null || true
        removed_anything=1
    fi
fi

if command -v systemctl >/dev/null 2>&1; then
    systemctl daemon-reload || true
fi

# --- remove group (if empty) -------------------------------------------------

if getent group "$GROUP" >/dev/null; then
    # Check if group has any members
    members=$(getent group "$GROUP" | awk -F: '{print $4}')
    if [ -z "$members" ]; then
        log "Removing empty '${GROUP}' group..."
        groupdel "$GROUP" 2>/dev/null || warn "Could not remove ${GROUP} group"
    else
        warn "Group '${GROUP}' still has members (${members}) — leaving intact."
        warn "Remove manually with: sudo groupdel ${GROUP}"
    fi
fi

# --- purge user data ---------------------------------------------------------

purge_home() {
    local home="$1"
    if [ -d "$home/.config/pvpn" ]; then
        log "Removing $home/.config/pvpn"
        rm -rf "$home/.config/pvpn"
    fi
    if [ -d "$home/.local/share/pvpn" ]; then
        log "Removing $home/.local/share/pvpn"
        rm -rf "$home/.local/share/pvpn"
    fi
}

if [ "$PURGE" -eq 1 ]; then
    log "Purging user config and session data..."
    if [ -n "${SUDO_USER:-}" ] && [ "$SUDO_USER" != "root" ]; then
        sudo_home=$(getent passwd "$SUDO_USER" | cut -d: -f6)
        [ -n "$sudo_home" ] && purge_home "$sudo_home"
    fi
    # Also scan /home for any other users that may have pVPN state.
    if [ -d /home ]; then
        for h in /home/*; do
            [ -d "$h" ] && purge_home "$h"
        done
    fi
    # Remove the daemon state directory, which holds the preboot kill
    # switch ruleset, pinned API IPs, and kill-switch state flag. Only
    # purged on --purge so a regular uninstall can keep the state for a
    # reinstall-later workflow.
    if [ -d /var/lib/pvpn ]; then
        log "Removing /var/lib/pvpn"
        rm -rf /var/lib/pvpn
    fi
    # The config dir is only removed on --purge too, so a plain uninstall
    # keeps the user's settings for a reinstall.
    if [ -d /etc/pvpn ]; then
        log "Removing /etc/pvpn"
        rm -rf /etc/pvpn
    fi
    # And tear down any live kill switch table so the unprivileged drop
    # policy doesn't survive the uninstall.
    if command -v nft >/dev/null 2>&1; then
        nft delete table inet pvpn_killswitch 2>/dev/null || true
    fi
fi

# --- summary -----------------------------------------------------------------

echo ""
if [ $removed_anything -eq 0 ] && [ $PURGE -eq 0 ]; then
    log "Nothing to remove — pVPN does not appear to be installed."
    exit 0
fi

printf '\033[1;32m✓\033[0m pVPN uninstalled.\n\n'
if [ $PURGE -eq 0 ]; then
    cat <<EOF
User config (~/.config/pvpn) and session data (~/.local/share/pvpn)
were preserved. To wipe them too, re-run with --purge:

  curl -fsSL https://raw.githubusercontent.com/YourDoritos/pVPN/main/uninstall.sh \\
    | sudo bash -s -- --purge
EOF
fi
