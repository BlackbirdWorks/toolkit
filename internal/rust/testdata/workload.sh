#!/usr/bin/env bash
# Fake workload: workload.sh <binary>. It writes a raw profile when asked and fails for a broken binary.
content=$(cat "$1")
if [[ "$content" == broken ]]; then
  echo "relay did not answer"
  exit 1
fi
if [[ -n "${LLVM_PROFILE_FILE:-}" && "$content" != silent ]]; then
  echo raw > "${LLVM_PROFILE_FILE/\%m-\%p/1}"
fi
echo "single: 100 req/s by $content ($GREETING)"
