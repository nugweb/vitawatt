#!/usr/bin/env bash
set -euo pipefail

# Check relative Markdown links and heading anchors in repository docs.
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$root"

fail=0
files=()
while IFS= read -r file; do
  case "$file" in
    ./docs/prd/*|./docs/task/*|./tmp/*|./data/*) continue ;;
  esac
  files+=("${file#./}")
done < <(find . -type f -name '*.md' -not -path './.git/*' -not -path './tmp/*' -not -path './data/*' | sort)

slugify_heading() {
  sed -e 's/<[^>]*>//g' -e 's/^#*[[:space:]]*//' -e 's/[[:space:]]*$//' \
    | tr '[:upper:]' '[:lower:]' \
    | sed -e 's/[^a-z0-9 _-]//g' -e 's/ /-/g'
}

has_anchor() {
  local target=$1 want=$2
  while IFS= read -r heading; do
    [ "$(printf '%s\n' "$heading" | slugify_heading)" = "$want" ] && return 0
  done < <(grep -E '^#{1,6} ' "$target" || true)
  return 1
}

for file in "${files[@]}"; do
  dir=$(dirname "$file")
  while IFS= read -r match; do
    [ -n "$match" ] || continue
    # Extract the link target from [text](target).
    target=${match#*](}
    target=${target%)}
    target=${target%% *}
    case "$target" in
      http://*|https://*|mailto:*|tel:*|'#'*) ;;
    esac
    case "$target" in
      http://*|https://*|mailto:*|tel:*)
        continue ;;
    esac
    path=${target%%#*}
    anchor=""
    if [ "$path" != "$target" ]; then
      anchor=${target#*#}
    fi
    if [ -z "$path" ]; then
      resolved=$file
    else
      resolved="$dir/$path"
      resolved=${resolved#./}
      # Normalize simple ./ segments.
      while [[ "$resolved" == */./* ]]; do
        resolved=${resolved//\/.\//\/}
      done
      case "$resolved" in
        ../*|*/../*)
          resolved=$(cd "$dir" && realpath -m -- "$path" 2>/dev/null | sed "s#^$root/##")
          ;;
      esac
    fi
    if [ ! -e "$resolved" ]; then
      echo "$file: broken link target '$target' (missing $resolved)" >&2
      fail=1
      continue
    fi
    if [ -n "$anchor" ] && [ -f "$resolved" ]; then
      case "$resolved" in
        *.md)
          if ! has_anchor "$resolved" "$anchor"; then
            echo "$file: missing anchor '#$anchor' in $resolved" >&2
            fail=1
          fi
          ;;
      esac
    fi
  done < <(grep -oE '\[[^]]*\]\([^)]+\)' "$file" || true)
done

if [ "$fail" -ne 0 ]; then
  echo "docs link check failed" >&2
  exit 1
fi
echo "docs link check passed (${#files[@]} files)"
