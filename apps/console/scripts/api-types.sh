#!/usr/bin/env bash
# Regenerate the console's wire types from the OpenAPI contracts.
#   bash scripts/api-types.sh          -> write src/generated/*.ts
#   bash scripts/api-types.sh --check  -> fail if the committed types are stale
# Run it through npm (`npm run api-types`) so node_modules/.bin is on PATH.
set -euo pipefail
cd "$(dirname "$0")/.."

specs=(identity reports catalogue routing sbc compliance charging billing mnogateway payments)

generate() {
  local out="$1"
  mkdir -p "$out"
  for spec in "${specs[@]}"; do
    npx --no-install openapi-typescript "../../api/openapi/${spec}.json" \
      -o "${out}/${spec}.ts" --default-non-nullable false
  done
}

if [ "${1:-}" = "--check" ]; then
  tmp="$(mktemp -d)"
  trap 'rm -rf "$tmp"' EXIT
  generate "$tmp"
  if diff -ru src/generated "$tmp"; then
    echo "api-types: console types match api/openapi"
  else
    echo "api-types: console types are stale; run 'npm run api-types'" >&2
    exit 1
  fi
else
  generate src/generated
fi
