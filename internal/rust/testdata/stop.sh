#!/usr/bin/env bash
# Waits until it is interrupted: stop.sh <work dir>
trap 'echo stopped cleanly; exit 0' INT
mkfifo "$1/never"
echo ready
read -r _ <> "$1/never"
