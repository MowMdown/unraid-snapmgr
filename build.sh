#!/usr/bin/env bash
# Build the plugin package and publish a GitHub release.
#   ./build.sh            build + release (version = today, YYYY.MM.DD)
#   ./build.sh --local    build the .tgz and snapmgr.plg only
#   VERSION=2026.12.14a ./build.sh   second release on the same day
set -euo pipefail
cd "$(dirname "$0")"

name="snapmgr"
version="${VERSION:-$(date '+%Y.%m.%d')}"
local_only=false
[ "${1:-}" = "--local" ] && local_only=true

if ! $local_only; then
    gh auth status >/dev/null
    [ -z "$(git status --porcelain)" ] || { echo "Commit your changes first."; exit 1; }
    git rev-parse -q --verify "refs/tags/$version" >/dev/null && { echo "Tag $version exists; set VERSION=${version}a"; exit 1; }
fi

echo "Building $version..."
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o "plugin/$name" .
echo "$version" > plugin/VERSION
# The UI as served inside Unraid (ui.php), next to the embedded copy.
rm -rf plugin/ui && cp -R web/static plugin/ui

pkg="$name-$version.tgz"
owner=(--owner=0 --group=0)
tar --version 2>/dev/null | grep -q GNU || owner=(--uid 0 --gid 0)
COPYFILE_DISABLE=1 tar "${owner[@]}" --exclude .DS_Store -czf "$pkg" -C plugin .

md5=$(md5sum "$pkg" 2>/dev/null | awk '{print $1}' || true)
[ -n "$md5" ] || md5=$(md5 -q "$pkg")

last=$(git describe --tags --abbrev=0 2>/dev/null || true)
changes=$(git log --pretty='- %s' ${last:+"$last"..HEAD} 2>/dev/null || true)
[ -n "$changes" ] || changes="- Initial release"
# Escape for XML: commit messages can contain & < >.
changes_xml=$(printf '%s' "$changes" | sed -e 's/&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g')

# Plain-string replace (no regex/& surprises in commit messages).
VERSION_V="$version" MD5_V="$md5" CHANGES_V="$changes_xml" awk '
  function rep(s, k, v,   i) { while ((i = index(s, k)) > 0) s = substr(s, 1, i-1) v substr(s, i+length(k)); return s }
  { l = rep($0, "##version##", ENVIRON["VERSION_V"]); l = rep(l, "##md5##", ENVIRON["MD5_V"]); print rep(l, "##changes##", ENVIRON["CHANGES_V"]) }
' "template/$name.plg" > "$name.plg"
if command -v xmllint >/dev/null; then xmllint --noout "$name.plg"; fi

if $local_only; then
    echo "Built $pkg and $name.plg (not released)."
    exit 0
fi

git add "$name.plg"
git commit -m "Release $version"
git tag "$version"
git push origin HEAD "$version"
gh release create "$version" "$pkg" --title "$version" --notes "$changes"
echo "Released $version"
