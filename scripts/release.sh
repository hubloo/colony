#!/usr/bin/env bash
# Cuts a release of Colony: tags the tip of origin/main as vX.Y.Z, or vX.Y.Z-rc.N for a candidate,
# and pushes the tag; the release workflow then publishes the GitHub Release.
#
#   scripts/release.sh [--rc] [--bump auto|patch|minor|major] [--dry-run] [--yes]
#
#   --rc        a candidate: a pre-release that go install @latest skips
#   --bump      auto takes the bump of the conventional commits, as git-cliff computes it
#   --dry-run   prints the version and the notes, tags nothing
#   --yes       tags and pushes without asking
#
# In a terminal, it asks for what the options leave out, shows the notes and asks to confirm.
# Without one (an agent), --bump and one of --yes or --dry-run are required.
#
#   scripts/release.sh --publish vX.Y.Z[-rc.N]
#
# Publishes the GitHub Release of a tag, as the release workflow does once the tag is pushed: the tag
# must be on main and its CI green; a candidate is a pre-release, never the latest release.
#
# The version and the notes always run from the last final release, so that the candidates never
# cut the notes of the final one: cliff.toml makes git-cliff see the final tags alone.

set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
git_cliff="$root/node_modules/.bin/git-cliff"
final_pattern='^v[0-9]+\.[0-9]+\.[0-9]+$'
release_pattern='^v[0-9]+\.[0-9]+\.[0-9]+(-rc\.[1-9][0-9]*)?$'

die() {
  echo "release: $*" >&2
  exit 1
}

usage() {
  echo "release: $*" >&2
  exit 2
}

help() {
  sed -n '2,/^$/s/^# \{0,1\}//p' "$0"
}

tmp="$(mktemp -d "${TMPDIR:-/tmp}/release.XXXXXX")"
trap 'rm -rf "$tmp"' EXIT

# git-cliff with the cliff.toml of origin/main, never the one of the worktree, which a branch may
# have changed.
cliff() {
  local out
  if ! out="$("$git_cliff" --config "$tmp/cliff.toml" --repository "$(git rev-parse --show-toplevel)" "$@" 2>"$tmp/cliff.err")"; then
    cat "$tmp/cliff.err" >&2
    die "git-cliff failed"
  fi
  printf '%s\n' "$out"
}

# The last final tag reachable from a commit, the tags of the commit itself left out: a candidate
# and the final it was promoted to share their commit, and both run from the final before them.
# Nothing before the first release.
previous_final() {
  local args=(--tags --abbrev=0 --match 'v[0-9]*.[0-9]*.[0-9]*' --exclude '*-*') tag
  for tag in $(git tag --points-at "$1"); do
    args+=(--exclude "$tag")
  done
  git describe "${args[@]}" "$1" 2>/dev/null || true
}

# The commits of a release on a commit: since the last final release, or all of them before the
# first. An explicit range, so that the notes never depend on the branch checked out.
cliff_range() {
  local previous
  previous="$(previous_final "$1")"
  if [ -n "$previous" ]; then
    echo "$previous..$1"
  else
    echo "$1"
  fi
}

# The notes of a tag on a commit.
notes() {
  local range
  range="$(cliff_range "$2")"
  cliff --strip header --tag "$1" "$range"
}

# The highest final tag: the release GitHub shows as the latest.
latest_final() {
  git tag -l --sort=v:refname 'v*' | { grep -E "$final_pattern" || true; } | awk 'END { print }'
}

# The final version a bump gives the commits since the last final release.
target_version() {
  local range
  range="$(cliff_range "$2")"
  cliff --bump "$1" --bumped-version "$range"
}

# The next candidate of a version: rc.1, then one past the highest tagged.
next_candidate() {
  local n=0 tag
  for tag in $(git tag -l "$1-rc.*"); do
    tag="${tag##*-rc.}"
    case "$tag" in '' | *[!0-9]*) continue ;; esac
    if [ "$tag" -gt "$n" ]; then
      n="$tag"
    fi
  done
  echo "$1-rc.$((n + 1))"
}

# The conclusion of the CI of a commit on main: empty while it runs, or when it never ran.
ci_conclusion() {
  gh run list --workflow ci.yml --commit "$1" --event push --limit 1 \
    --json conclusion --jq '.[0].conclusion // ""'
}

require_green() {
  local short conclusion
  short="$(git rev-parse --short "$1")"
  conclusion="$(ci_conclusion "$1")" || die "gh could not read the CI of $short"
  case "$conclusion" in
  success) ;;
  '') die "the CI of $short has not succeeded yet: wait for it to finish, then run again" ;;
  *) die "the CI of $short ended in $conclusion: release a commit whose CI is green" ;;
  esac
}

tag_exists() {
  git rev-parse -q --verify "refs/tags/$1" >/dev/null ||
    [ -n "$(git ls-remote --tags origin "refs/tags/$1")" ]
}

# Fetches main and the tags, and keeps the cliff.toml of main for git-cliff.
fetch_main() {
  git fetch -q --tags --force origin main
  git show origin/main:cliff.toml >"$tmp/cliff.toml"
}

# An answer typed in the terminal; the end of the input cancels.
ask() {
  local answer
  read -r -p "$1" answer || die "cancelled, nothing tagged"
  echo "$answer"
}

ask_kind() {
  local answer
  echo "  1) candidate  a pre-release, vX.Y.Z-rc.N, that go install @latest skips"
  echo "  2) final"
  while :; do
    answer="$(ask "Candidate or final? [1-2] ")"
    case "$answer" in
    1) kind=rc && return ;;
    2) kind=final && return ;;
    esac
  done
}

# Shows the version each bump gives the commits of a commit, then asks for one.
ask_bump() {
  local bumps=(auto patch minor major) i version answer
  for i in 0 1 2 3; do
    version="$(target_version "${bumps[$i]}" "$1")"
    if [ "$kind" = rc ]; then
      version="$(next_candidate "$version")"
    fi
    printf '  %d) %-6s %s%s\n' "$((i + 1))" "${bumps[$i]}" "$version" \
      "$([ "$i" = 0 ] && echo "  as git-cliff reads the commits")"
  done
  while :; do
    answer="$(ask "Bump? [1-4] ")"
    case "$answer" in
    [1-4]) bump="${bumps[$((answer - 1))]}" && return ;;
    esac
  done
}

confirm() {
  local answer
  answer="$(ask "$1")"
  case "$answer" in
  y | Y | yes) ;;
  *) die "cancelled, nothing tagged" ;;
  esac
}

cut() {
  if [ ! -t 0 ]; then
    [ -n "$bump" ] || usage "no terminal to ask in: pass --bump auto|patch|minor|major"
    $dry_run || $yes || usage "no terminal to confirm in: pass --yes to tag, or --dry-run to look"
    kind="${kind:-final}"
  fi
  [ -x "$git_cliff" ] || die "git-cliff is missing from node_modules: run pnpm install"

  fetch_main
  local sha short released
  sha="$(git rev-parse origin/main)"
  short="$(git rev-parse --short "$sha")"
  require_green "$sha"
  released="$(git tag --points-at "$sha" | grep -E "$final_pattern" || true)"
  [ -z "$released" ] || die "$short is already released as $released: nothing to release"
  if [ -z "$kind" ]; then
    ask_kind
  fi
  if [ "$kind" = rc ] && [ -n "$(git tag --points-at "$sha")" ]; then
    die "$short is already tagged $(git tag --points-at "$sha" | paste -s -d ' ' -): a new candidate needs new commits"
  fi
  if [ -z "$bump" ]; then
    ask_bump "$sha"
  fi

  local version text
  version="$(target_version "$bump" "$sha")"
  if [ "$kind" = rc ]; then
    version="$(next_candidate "$version")"
  fi
  ! tag_exists "$version" || die "$version already exists: someone released it first"
  text="$(notes "$version" "$sha")"

  if $dry_run; then
    printf '%s %s\n\n%s\n' "$version" "$short" "$text"
    return
  fi
  if ! $yes; then
    printf '\n%s\n\n' "$text"
    confirm "Tag $short (origin/main) as $version and push it? [y/N] "
  fi
  git tag -a "$version" -m "$version" "$sha"
  # A tag left behind would make the next run take the commit for released.
  if ! git push -q origin "refs/tags/$version"; then
    git tag -d "$version" >/dev/null
    die "could not push $version: nothing released"
  fi
  echo "release: tagged $short as $version and pushed it; the release workflow publishes it"
}

publish() {
  printf '%s\n' "$1" | grep -Eq "$release_pattern" ||
    usage "$1 is not a version to release: vX.Y.Z or vX.Y.Z-rc.N"
  [ -x "$git_cliff" ] || die "git-cliff is missing from node_modules: run pnpm install"

  fetch_main
  local sha short text flags=(--latest=false)
  sha="$(git rev-list -n 1 "refs/tags/$1" 2>/dev/null)" || die "there is no tag $1"
  short="$(git rev-parse --short "$sha")"
  git merge-base --is-ancestor "$sha" origin/main ||
    die "$1 is on $short, which is not on main: only main is released"
  require_green "$sha"
  # A final release published after a higher one (a run again, or runs out of order) is not the
  # latest.
  case "$1" in
  *-rc.*) flags=(--prerelease --latest=false) ;;
  "$(latest_final)") flags=(--latest) ;;
  esac
  text="$(notes "$1" "$sha")"
  printf '%s\n' "$text" | gh release create "$1" --title "$1" --notes-file - --verify-tag "${flags[@]}"
  echo "release: published $1"
}

kind=
bump=
dry_run=false
yes=false
publish_tag=
while [ $# -gt 0 ]; do
  case "$1" in
  --publish)
    [ $# -ge 2 ] || usage "--publish takes a tag"
    publish_tag="$2"
    shift
    ;;
  --rc) kind=rc ;;
  --bump)
    [ $# -ge 2 ] || usage "--bump takes auto, patch, minor or major"
    bump="$2"
    shift
    ;;
  --bump=*) bump="${1#--bump=}" ;;
  --dry-run) dry_run=true ;;
  --yes | -y) yes=true ;;
  -h | --help)
    help
    exit 0
    ;;
  *) usage "unknown option $1 (see --help)" ;;
  esac
  shift
done
case "$bump" in
'' | auto | patch | minor | major) ;;
*) usage "--bump takes auto, patch, minor or major, not $bump" ;;
esac

if [ -z "$publish_tag" ]; then
  cut
elif [ -n "$kind$bump" ] || $dry_run || $yes; then
  usage "--publish takes no other option"
else
  publish "$publish_tag"
fi
