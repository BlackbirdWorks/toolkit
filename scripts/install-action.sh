#!/usr/bin/env bash
# Installs the BlackbirdWorks toolkit CLI onto PATH (and optionally writes bin= to GITHUB_OUTPUT).
# Resolution order:
#   1. Prebuilt release binary from GitHub Releases (when INPUT_VERSION is vX.Y.Z, or ACTION_ROOT/VERSION
#      contains vX.Y.Z and INPUT_VERSION != "source"), verified via checksums.txt sha256.
#      With INPUT_CHECKSUMS_SHA256 the checksums.txt itself must match that value, and any failure is fatal.
#      INPUT_REQUIRE_CHECKSUM=true refuses to install a release without it.
#   2. Cached or fresh `go build ./cmd/toolkit` from ACTION_ROOT (fallback when unreleased or source requested).
set -euo pipefail

action_root="${ACTION_ROOT:?ACTION_ROOT must be set}"
req_version="${INPUT_VERSION:-}"
cache_root="${RUNNER_TOOL_CACHE:-${RUNNER_TEMP:-/tmp}}"
write_bin="${WRITE_BIN_OUTPUT:-1}"
pin="$(printf '%s' "${INPUT_CHECKSUMS_SHA256:-}" | tr -d '[:space:]' | tr 'A-F' 'a-f')"
require_pin="${INPUT_REQUIRE_CHECKSUM:-false}"
[[ -n "$require_pin" ]] || require_pin=false

if [[ "$require_pin" != "true" && "$require_pin" != "false" ]]; then
  echo "::error::require-checksum must be true or false" >&2
  exit 1
fi
if [[ -n "$pin" && ! "$pin" =~ ^[0-9a-f]{64}$ ]]; then
  echo "::error::checksums-sha256 must be 64 hexadecimal characters" >&2
  exit 1
fi

sha256_of() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{ print $1 }'
  else
    shasum -a 256 "$1" | awk '{ print $1 }'
  fi
}

detect_os() {
  case "$(uname -s)" in
    Linux) echo "linux" ;;
    Darwin) echo "darwin" ;;
    MINGW*|MSYS*|CYGWIN*) echo "windows" ;;
    *) echo "::error::unsupported OS: $(uname -s)" >&2; exit 1 ;;
  esac
}

detect_arch() {
  case "$(uname -m)" in
    x86_64|amd64) echo "amd64" ;;
    aarch64|arm64) echo "arm64" ;;
    *) echo "::error::unsupported architecture: $(uname -m)" >&2; exit 1 ;;
  esac
}

publish_bin() {
  local dir="$1"
  local bin="$dir/toolkit"
  if [[ -f "$dir/toolkit.exe" ]]; then
    bin="$dir/toolkit.exe"
  fi
  if [[ -n "${GITHUB_PATH:-}" ]]; then
    echo "$dir" >> "$GITHUB_PATH"
  fi
  if [[ "$write_bin" == "1" && -n "${GITHUB_OUTPUT:-}" ]]; then
    echo "bin=$bin" >> "$GITHUB_OUTPUT"
  fi
}

os_name="$(detect_os)"
arch_name="$(detect_arch)"
semver_re='^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$'
version="$req_version"
if [[ -z "$version" && "${GITHUB_ACTION_REF:-}" =~ $semver_re ]]; then
  version="$GITHUB_ACTION_REF"
fi
if [[ -z "$version" && -f "$action_root/VERSION" ]]; then
  version="$(tr -d '[:space:]' < "$action_root/VERSION")"
fi

# A pin only applies to a release, so it must not be dropped silently for anything else.
if [[ "$req_version" != "source" && ! "$version" =~ $semver_re && ( -n "$pin" || "$require_pin" == "true" ) ]]; then
  echo "::error::checksums-sha256 and require-checksum need a vX.Y.Z version or version: source" >&2
  exit 1
fi

if [[ "$req_version" != "source" && "$version" =~ $semver_re ]]; then
  dest="$cache_root/toolkit/$version/$os_name-$arch_name"
  if [[ -n "$pin" ]]; then
    # Only a verified install is ever stored under the pin.
    dest="$dest-$pin"
  elif [[ "$require_pin" == "true" ]]; then
    echo "::error::checksums-sha256 is required (require-checksum is true)" >&2
    exit 1
  else
    echo "::warning::toolkit $version is not pinned by checksums-sha256; a replaced release would be accepted" >&2
  fi
  if [[ -x "$dest/toolkit" || -x "$dest/toolkit.exe" ]]; then
    publish_bin "$dest"
    exit 0
  fi

  ver_num="${version#v}"
  ext="tar.gz"
  if [[ "$os_name" == "windows" ]]; then
    ext="zip"
  fi
  archive="toolkit_${ver_num}_${os_name}_${arch_name}.${ext}"
  base_url="https://github.com/BlackbirdWorks/toolkit/releases/download/${version}"
  tmp="$(mktemp -d)"
  trap 'rm -rf "$tmp"' EXIT

  download_release() {
    local -a extra=("$@")
    curl -sSfL "${extra[@]}" -o "$tmp/$archive" "$base_url/$archive" \
      && curl -sSfL "${extra[@]}" -o "$tmp/checksums.txt" "$base_url/checksums.txt"
  }

  downloaded=0
  if download_release; then
    downloaded=1
  elif [[ -n "${GH_TOKEN:-}" ]] && download_release -H "Authorization: Bearer ${GH_TOKEN}"; then
    downloaded=1
  fi

  if [[ "$downloaded" != "1" && -n "$pin" ]]; then
    echo "::error::cannot download toolkit $version, which checksums-sha256 pins" >&2
    exit 1
  fi

  if [[ "$downloaded" == "1" ]]; then
    if [[ -n "$pin" && "$(sha256_of "$tmp/checksums.txt")" != "$pin" ]]; then
      echo "::error::checksums.txt does not match checksums-sha256 for $version" >&2
      exit 1
    fi
    expected="$(awk -v f="$archive" '$2 == f { print $1 }' "$tmp/checksums.txt")"
    if [[ -z "$expected" ]]; then
      echo "::error::checksums.txt does not contain an entry for $archive" >&2
      exit 1
    fi
    actual="$(sha256_of "$tmp/$archive")"
    if [[ "$actual" != "$expected" ]]; then
      echo "::error::checksum mismatch for $archive (expected $expected, got $actual)" >&2
      exit 1
    fi
    mkdir -p "$dest"
    if [[ "$ext" == "zip" ]]; then
      unzip -q "$tmp/$archive" -d "$dest"
    else
      tar -xzf "$tmp/$archive" -C "$dest"
    fi
    chmod +x "$dest/toolkit" 2>/dev/null || chmod +x "$dest/toolkit.exe"
    publish_bin "$dest"
    exit 0
  fi
  echo "::notice::prebuilt toolkit $version not available for $os_name/$arch_name; building from source" >&2
fi

if ! command -v go >/dev/null 2>&1; then
  echo "::error::go toolchain is required to build toolkit from source" >&2
  exit 1
fi

src_hash="$(find "$action_root/cmd" "$action_root/internal" "$action_root/go.mod" "$action_root/go.sum" -type f 2>/dev/null | sort | xargs sha256sum 2>/dev/null | sha256sum | awk '{ print substr($1,1,16) }')"
if [[ -z "$src_hash" ]]; then
  src_hash="local"
fi
dest="$cache_root/toolkit/source-${src_hash}/$os_name-$arch_name"
bin_name="toolkit"
if [[ "$os_name" == "windows" ]]; then
  bin_name="toolkit.exe"
fi

if [[ ! -x "$dest/$bin_name" ]]; then
  mkdir -p "$dest"
  (cd "$action_root" && go build -trimpath -o "$dest/$bin_name" ./cmd/toolkit)
fi

publish_bin "$dest"
