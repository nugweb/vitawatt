#!/usr/bin/env bash
set -euo pipefail

# Every third-party action used by a workflow must be pinned to a full
# 40-character commit SHA, with the human-readable version kept in a comment.
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
fail=0
shopt -s nullglob
files=("$root"/.github/workflows/*.yml "$root"/.github/workflows/*.yaml)
if [ "${#files[@]}" -eq 0 ]; then
  echo "no workflow files found under .github/workflows" >&2
  exit 1
fi

for file in "${files[@]}"; do
  while IFS= read -r line || [ -n "$line" ]; do
    if [[ "$line" =~ ^[[:space:]]*(-[[:space:]]*)?uses[[:space:]]*:[[:space:]]*([^[:space:]#]+) ]]; then
      ref=${BASH_REMATCH[2]}
      ref=${ref%\"}
      ref=${ref#\"}
      ref=${ref%\'}
      ref=${ref#\'}
      if [[ "$ref" == ./* ]]; then
        continue
      fi
      if [[ ! "$ref" =~ @[0-9a-f]{40}$ ]]; then
        echo "$file: uses: $ref is not pinned to a full 40-character commit SHA" >&2
        fail=1
      fi
    fi
  done < "$file"
done

exit "$fail"
