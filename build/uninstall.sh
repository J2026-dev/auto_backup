#!/usr/bin/env bash
set -euo pipefail

if [[ "$(id -u)" -ne 0 ]]; then
    echo "This uninstaller must run as root" >&2
    exit 1
fi

# Remove only this fork's installation, not a coexisting legacy Agent or
# third-party tools. The configuration includes credentials and offline results.
agent=/usr/local/bin/auto_backup-agent
unit=/etc/systemd/system/auto_backup-agent.service
openrc=/etc/init.d/auto_backup-agent
pidfile=/run/auto_backup-agent.pid

echo "==> Stopping auto_backup Agent..."
if [[ -f "$unit" ]]; then
    systemctl stop auto_backup-agent
    systemctl disable auto_backup-agent
    rm -f -- "$unit"
    systemctl daemon-reload
elif [[ -f "$openrc" ]]; then
    if rc-service auto_backup-agent status &>/dev/null; then
        rc-service auto_backup-agent stop
    fi
    rc-update del auto_backup-agent default
    rm -f -- "$openrc"
elif [[ -f "$pidfile" ]]; then
    read -r pid < "$pidfile"
    if [[ ! "$pid" =~ ^[1-9][0-9]*$ ]]; then
        echo "Invalid PID file; check the Agent manually." >&2
        exit 1
    fi
    if [[ -d "/proc/$pid" ]]; then
        if [[ ! "/proc/$pid/exe" -ef "$agent" ]]; then
            echo "PID belongs to another executable. Check the Agent manually." >&2
            exit 1
        fi
        kill -TERM "$pid"
        for ((n=0; n<50; n++)); do
            [[ "/proc/$pid/exe" -ef "$agent" ]] || break
            sleep 0.2
        done
        if [[ "/proc/$pid/exe" -ef "$agent" ]]; then
            echo "Agent is still running; aborting uninstall." >&2
            exit 1
        fi
    fi
    rm -f -- "$pidfile"
fi
rm -f -- "$agent"
echo "==> auto_backup Agent removed. Preserved /etc/auto_backup, logs, restic and rclone."
