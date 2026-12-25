#!/usr/bin/env bash
# Runs until it is interrupted. A busy loop: bash runs the trap between two commands, so no interrupt is lost,
# as one could be just before a blocking builtin.
trap 'echo stopped cleanly; exit 0' INT
echo ready
while :; do :; done
