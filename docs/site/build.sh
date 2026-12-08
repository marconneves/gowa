#!/usr/bin/env bash
# Assembles the GitHub Pages site: the static pages here plus the OpenAPI
# contract and the guides from docs/, copied as they are (never duplicated in git).
# Usage: docs/site/build.sh [output-dir]   (default: _site)
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
docs="$(dirname "$here")"
out="${1:-_site}"
rm -rf "$out"
mkdir -p "$out/guides"
cp "$here"/index.html "$here"/reference.html "$here"/guide.html "$here"/style.css "$out/"
cp "$docs/openapi.yaml" "$out/openapi.yaml"
for guide in labels calls webhook-payload chatwoot interactive-messages mcp-oauth media-storage neon; do
  cp "$docs/$guide.md" "$out/guides/$guide.md"
done
touch "$out/.nojekyll"
echo "Site assembled in $out"
