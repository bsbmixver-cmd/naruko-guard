#!/bin/bash
# collect-states.sh — Collect Canary state files from all machines → push to LIVA #2
# Runs on Mac (the only host that can reach all subnets) via LaunchAgent
#
# Flow: pull from each machine → local staging → push to LIVA #2 stateDir
#
# Network topology:
#   Mac (192.168.4.47) → sena-mac (10.0.0.2, direct en0)
#   Mac → LIVA #1 (192.168.1.3, via eero→FG-60F)
#   Mac → win-book (192.168.4.49, via eero)
#   Mac → LIVA #2 (10.0.0.4, via ProxyJump raspi)

STAGING_DIR="/tmp/naruko-states-staging"
REMOTE_DIR="/var/lib/naruko-states"
LIVA2_JUMP="sena@192.168.4.31"
LIVA2_HOST="sena@10.0.0.4"

mkdir -p "$STAGING_DIR"

# --- Mac (local) ---
# Canary now writes directly to state-sena-macbook.json
if [ -f /var/log/naruko-guard/state-sena-macbook.json ]; then
    cp /var/log/naruko-guard/state-sena-macbook.json "$STAGING_DIR/state-sena-macbook.json"
fi

# --- sena-mac (Mac mini M4, direct en0) ---
scp -o ConnectTimeout=5 -o BatchMode=yes \
    sena@10.0.0.2:/var/log/naruko-guard/.naruko-state.json \
    "$STAGING_DIR/state-sena-mac.json" 2>/dev/null

# --- LIVA #1 (Kali, FG-60F internal) ---
scp -o ConnectTimeout=5 -o BatchMode=yes \
    sena@192.168.1.3:/var/log/naruko-guard/.naruko-state.json \
    "$STAGING_DIR/state-liva-kali.json" 2>/dev/null

# --- win-book (Windows, eero WiFi) ---
scp -o ConnectTimeout=5 -o BatchMode=yes \
    bsbmi@192.168.4.49:C:/naruko-guard/state.json \
    "$STAGING_DIR/state-win-book.json" 2>/dev/null

# --- Push all to LIVA #2 ---
# LIVA #2's own state is already written directly to stateDir
for f in "$STAGING_DIR"/state-*.json; do
    [ -f "$f" ] || continue
    scp -o ConnectTimeout=10 -o BatchMode=yes -o ProxyJump="$LIVA2_JUMP" \
        "$f" "${LIVA2_HOST}:${REMOTE_DIR}/$(basename "$f")" 2>/dev/null
done
