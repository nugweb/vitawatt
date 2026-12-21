#!/usr/bin/env bash
set -euo pipefail

# Scan files that will be tracked by git for personal data patterns:
# absolute home paths, MAC addresses outside the documentation range,
# serial-number-like fields, QID values, and private key blocks.
# Planning documents under docs/prd, docs/task, and tmp are ignored.
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$root"

fail=0
files=()
while IFS= read -r -d '' file; do
  case "$file" in
    docs/prd/*|docs/task/*|tmp/*) continue ;;
  esac
  [ -f "$file" ] || continue
  files+=("$file")
done < <(git ls-files -z --cached --others --exclude-standard)

if [ "${#files[@]}" -eq 0 ]; then
  echo "no tracked files to scan" >&2
  exit 1
fi

report() {
  local file=$1 line=$2 detail=$3
  echo "$file:$line: $detail" >&2
  fail=1
}

for file in "${files[@]}"; do
  # Absolute user home directory paths.
  while IFS= read -r hit; do
    [ -n "$hit" ] || continue
    ln=${hit%%:*}
    report "$file" "$ln" "home directory path: ${hit#*:}"
  done < <(grep -nIE '/(home|Users)/[A-Za-z0-9._-]+' "$file" || true)

  # MAC addresses, excluding the RFC 7042 documentation prefix 00:00:5E:00:53:xx.
  while IFS= read -r hit; do
    [ -n "$hit" ] || continue
    ln=${hit%%:*}
    value=${hit#*:}
    if ! printf '%s\n' "$value" | grep -qiE '^00:00:5e:00:53:[0-9a-f]{2}$'; then
      report "$file" "$ln" "MAC address: $value"
    fi
  done < <(grep -oInE '\b([0-9A-Fa-f]{2}:){5}[0-9A-Fa-f]{2}\b' "$file" || true)

  # Serial-number-like fields with a concrete value (must include a digit, so
  # Go struct fields such as "Serial: SimSerialLister{}" do not match).
  while IFS= read -r hit; do
    [ -n "$hit" ] || continue
    ln=${hit%%:*}
    report "$file" "$ln" "serial-like field: ${hit#*:}"
  done < <(grep -nIEi '\b(serial([[:space:]]*(number|no\.?|#))?|s/n)\b[[:space:]]*[:=][[:space:]]*[A-Za-z0-9._-]*[0-9][A-Za-z0-9._-]{3,}' "$file" || true)

  # QID fields with a concrete value.
  while IFS= read -r hit; do
    [ -n "$hit" ] || continue
    ln=${hit%%:*}
    report "$file" "$ln" "QID field: ${hit#*:}"
  done < <(grep -nIE '\bQID\b[[:space:]]*[:=][[:space:]]*[A-Za-z0-9][A-Za-z0-9._-]{3,}' "$file" || true)

  # Private key blocks.
  while IFS= read -r hit; do
    [ -n "$hit" ] || continue
    ln=${hit%%:*}
    report "$file" "$ln" "private key block"
  done < <(grep -nIE -- '-----BEGIN [A-Z ]*PRIVATE KEY-----' "$file" || true)
done

if [ "$fail" -ne 0 ]; then
  echo "private data scan failed" >&2
  exit 1
fi
echo "private data scan passed (${#files[@]} tracked files)"
