#!/usr/bin/env bash
# The tests of scripts/release.sh. Each replays a history on a throwaway repository, with a bare
# origin and a fake gh, and runs the script as a person or an agent would. The script runs with
# /bin/bash: on a Mac, the bash 3.2 it has to run on.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"

# The git of the tests runs without the variables and the configuration of whoever runs them: a hook
# or git rebase --exec sets GIT_DIR, which would point them at the repository of Colony itself.
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_OBJECT_DIRECTORY GIT_COMMON_DIR
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_NAME=test GIT_AUTHOR_EMAIL=test@example.com
export GIT_COMMITTER_NAME=test GIT_COMMITTER_EMAIL=test@example.com
export LC_ALL=C

# A bare origin whose main holds cliff.toml, a clone of it to work in, and a gh that answers the CI
# of a commit with $FAKE_CI (success unless set), after running $FAKE_CI_HOOK when set, and writes
# the releases it creates to $GH_LOG.
setup() {
  W="$(mktemp -d "${TMPDIR:-/tmp}/release-test.XXXXXX")"
  trap 'rm -rf "$W"' EXIT
  git init -q --bare "$W/origin.git"
  git --git-dir="$W/origin.git" symbolic-ref HEAD refs/heads/main
  git clone -q "$W/origin.git" "$W/work" 2>/dev/null
  cd "$W/work"
  git symbolic-ref HEAD refs/heads/main
  cp "$ROOT/cliff.toml" cliff.toml
  git add cliff.toml
  git commit -q -m "chore(release): add the changelog config"
  git push -q origin HEAD:main
  mkdir "$W/bin"
  cat >"$W/bin/gh" <<'EOF'
#!/usr/bin/env bash
case "$1 $2" in
"run list")
  if [ -n "${FAKE_CI_HOOK:-}" ]; then "$FAKE_CI_HOOK" >/dev/null 2>&1; fi
  printf '%s\n' "${FAKE_CI-success}"
  ;;
"release create") { echo "ARGS: ${*:3}"; cat; } >>"$GH_LOG" ;;
*) echo "fake gh: unexpected: $*" >&2; exit 1 ;;
esac
EOF
  chmod +x "$W/bin/gh"
  export PATH="$W/bin:$PATH" GH_LOG="$W/gh.log"
}

# An empty commit, pushed to the main of origin.
commit() {
  git commit -q --allow-empty -m "$1"
  git push -q origin HEAD:main
}

# An annotated tag of the tip of the main of origin, pushed.
tag_main() {
  git fetch -q origin main
  git tag -a "$1" -m "$1" origin/main
  git push -q origin "refs/tags/$1"
}

release() { /bin/bash "$ROOT/scripts/release.sh" "$@" </dev/null; }

# Runs the script in a terminal, as a person would, with expect (every Mac has it): the options of
# the script, then --, then pairs of the question to wait for and the line to answer it with.
release_in_terminal() {
  local args=()
  while [ "$1" != -- ]; do
    args+=("$1")
    shift
  done
  shift
  {
    echo 'set timeout 60'
    echo "spawn /bin/bash {$ROOT/scripts/release.sh} ${args[*]+"${args[*]}"}"
    while [ $# -gt 0 ]; do
      echo "expect -exact {$1} {} timeout { exit 124 } eof { exit 125 }"
      echo "send \"$2\\r\""
      shift 2
    done
    echo 'expect eof {} timeout { exit 124 }'
    echo 'lassign [wait] pid spawnid oserr status'
    echo 'exit $status'
  } >"$W/answers.exp"
  expect -f "$W/answers.exp"
}

origin_tags() { git --git-dir="$W/origin.git" tag | sort | paste -s -d ' ' -; }
tag_commit() { git --git-dir="$W/origin.git" rev-list -n 1 "$1"; }
origin_main() { git --git-dir="$W/origin.git" rev-parse main; }

# The version a dry run prints: the first word of its first line.
version_in() {
  local line="${1%%$'\n'*}"
  echo "${line%% *}"
}

fail() {
  echo "    $*" >&2
  exit 1
}
assert_eq() { [ "$1" = "$2" ] || fail "got '$1', want '$2'"; }
assert_contains() {
  case "$1" in *"$2"*) ;; *) fail "'$2' missing from: $1" ;; esac
}
assert_not_contains() {
  case "$1" in *"$2"*) fail "'$2' unexpected in: $1" ;; esac
}
# Runs a command that must end with the given exit code; its output goes to $W/out and $W/err.
assert_fails() {
  local want="$1" got=0
  shift
  "$@" >"$W/out" 2>"$W/err" || got=$?
  [ "$got" = "$want" ] || fail "exit $got, want $want: $*: $(cat "$W/err")"
}

test_first_release() {
  commit "feat(main): root"
  release --bump auto --yes >/dev/null
  assert_eq "$(origin_tags)" "v0.1.0"
  assert_eq "$(tag_commit v0.1.0)" "$(origin_main)"
}

test_candidates_keep_the_whole_changelog() {
  tag_main v0.3.0
  commit "feat(queue): a1"
  commit "fix(run): a2"
  release --rc --bump auto --yes >/dev/null
  commit "fix(env): b1"
  local rc
  rc="$(release --rc --bump auto --dry-run)"
  assert_eq "$(version_in "$rc")" "v0.4.0-rc.2"
  assert_contains "$rc" "feat: a1"
  assert_contains "$rc" "fix: b1"
  release --rc --bump auto --yes >/dev/null
  commit "fix(git): c1"
  local final
  final="$(release --bump auto --dry-run)"
  assert_eq "$(origin_tags)" "v0.3.0 v0.4.0-rc.1 v0.4.0-rc.2"
  assert_eq "$(version_in "$final")" "v0.4.0"
  assert_contains "$final" "feat: a1"
  assert_contains "$final" "fix: a2"
  assert_contains "$final" "fix: b1"
  assert_contains "$final" "fix: c1"
}

test_final_on_the_commit_of_a_candidate() {
  tag_main v0.3.0
  commit "fix(run): a"
  release --rc --bump auto --yes >/dev/null
  release --bump auto --yes >/dev/null
  assert_eq "$(origin_tags)" "v0.3.0 v0.3.1 v0.3.1-rc.1"
  assert_eq "$(tag_commit v0.3.1)" "$(tag_commit v0.3.1-rc.1)"
  assert_fails 1 release --rc --bump auto --yes
}

test_bumps() {
  tag_main v0.4.0
  commit "feat(api)!: break"
  assert_eq "$(version_in "$(release --bump auto --dry-run)")" "v0.5.0"
  assert_eq "$(version_in "$(release --bump patch --dry-run)")" "v0.4.1"
  assert_eq "$(version_in "$(release --bump minor --dry-run)")" "v0.5.0"
  assert_eq "$(version_in "$(release --bump major --dry-run)")" "v1.0.0"
}

test_refuses_a_red_ci() {
  commit "feat(main): root"
  export FAKE_CI=failure
  assert_fails 1 release --bump auto --yes
  assert_contains "$(cat "$W/err")" "$(git rev-parse --short origin/main)"
  assert_eq "$(origin_tags)" ""
}

test_refuses_a_running_ci() {
  commit "feat(main): root"
  export FAKE_CI=
  assert_fails 1 release --bump auto --yes
  assert_contains "$(cat "$W/err")" "wait"
  assert_eq "$(origin_tags)" ""
}

test_refuses_nothing_to_release() {
  tag_main v0.3.0
  assert_fails 1 release --bump auto --yes
  assert_fails 1 release --rc --bump auto --yes
  assert_eq "$(origin_tags)" "v0.3.0"
}

# Someone pushes the same tag while the script runs: here, as it reads the CI of the commit.
test_refuses_a_tag_cut_meanwhile() {
  commit "feat(main): root"
  git clone -q "$W/origin.git" "$W/other"
  printf '#!/usr/bin/env bash\ngit -C "%s" tag -a v0.1.0 -m v0.1.0\ngit -C "%s" push -q origin refs/tags/v0.1.0\n' \
    "$W/other" "$W/other" >"$W/cut-meanwhile"
  chmod +x "$W/cut-meanwhile"
  export FAKE_CI_HOOK="$W/cut-meanwhile"
  assert_fails 1 release --bump auto --yes
  assert_contains "$(cat "$W/err")" "v0.1.0"
  assert_eq "$(origin_tags)" "v0.1.0"
  assert_eq "$(git tag)" ""
}

test_tags_origin_main_from_another_branch() {
  commit "feat(main): pushed"
  git switch -q -c colony/x HEAD~1
  git commit -q --allow-empty -m "fix(env): local"
  local out
  out="$(release --bump auto --dry-run)"
  assert_contains "$out" "feat: pushed"
  assert_not_contains "$out" "fix: local"
  release --bump auto --yes >/dev/null
  assert_eq "$(tag_commit v0.1.0)" "$(origin_main)"
}

test_uses_the_changelog_config_of_main() {
  tag_main v0.3.0
  commit "fix(run): a"
  release --rc --bump auto --yes >/dev/null
  commit "fix(env): b"
  sed -i.bak 's/^tag_pattern = .*/tag_pattern = "v[0-9]*"/' cliff.toml
  local out
  out="$(release --bump auto --dry-run)"
  assert_contains "$out" "fix: a"
  assert_contains "$out" "fix: b"
}

test_dry_run_changes_nothing() {
  commit "feat(main): root"
  release --bump auto --dry-run >/dev/null
  assert_eq "$(origin_tags)" ""
  assert_eq "$(git tag)" ""
}

test_headless_needs_its_options() {
  commit "feat(main): root"
  assert_fails 2 release --yes
  assert_contains "$(cat "$W/err")" "--bump"
  assert_fails 2 release --bump auto
  assert_contains "$(cat "$W/err")" "--yes"
  assert_fails 2 release --bump huge --yes
  assert_fails 2 release --nope
  assert_eq "$(origin_tags)" ""
}

test_interactive_final() {
  tag_main v0.3.0
  commit "feat(queue): a"
  local out
  out="$(release_in_terminal -- "Candidate or final?" 2 "Bump?" 1 "push it?" y)"
  assert_contains "$out" "v0.4.0"
  assert_contains "$out" "v0.3.1"
  assert_contains "$out" "v1.0.0"
  assert_contains "$out" "feat: a"
  assert_eq "$(origin_tags)" "v0.3.0 v0.4.0"
}

test_interactive_candidate() {
  tag_main v0.3.0
  commit "feat(queue): a"
  release_in_terminal -- "Candidate or final?" 1 "Bump?" 1 "push it?" y >/dev/null
  assert_eq "$(origin_tags)" "v0.3.0 v0.4.0-rc.1"
}

test_interactive_answered_no() {
  tag_main v0.3.0
  commit "feat(queue): a"
  assert_fails 1 release_in_terminal -- "Candidate or final?" 2 "Bump?" 1 "push it?" n
  assert_eq "$(origin_tags)" "v0.3.0"
  assert_eq "$(git tag)" "v0.3.0"
}

test_interactive_options_answer_in_advance() {
  tag_main v0.3.0
  commit "feat(queue): a"
  release_in_terminal --rc --bump patch -- "push it?" y >/dev/null
  assert_eq "$(origin_tags)" "v0.3.0 v0.3.1-rc.1"
}

gh_args() { grep '^ARGS:' "$GH_LOG"; }

test_publish_a_final() {
  tag_main v0.3.0
  commit "feat(queue): a1"
  release --rc --bump auto --yes >/dev/null
  commit "fix(env): b1"
  release --bump auto --yes >/dev/null
  release --publish v0.4.0 >/dev/null
  assert_eq "$(gh_args)" "ARGS: v0.4.0 --title v0.4.0 --notes-file - --verify-tag --latest"
  assert_contains "$(cat "$GH_LOG")" "feat: a1"
  assert_contains "$(cat "$GH_LOG")" "fix: b1"
}

test_publish_a_candidate() {
  tag_main v0.3.0
  commit "feat(queue): a1"
  release --rc --bump auto --yes >/dev/null
  release --publish v0.4.0-rc.1 >/dev/null
  assert_eq "$(gh_args)" \
    "ARGS: v0.4.0-rc.1 --title v0.4.0-rc.1 --notes-file - --verify-tag --prerelease --latest=false"
  assert_contains "$(cat "$GH_LOG")" "feat: a1"
}

test_publish_an_older_final() {
  tag_main v0.3.0
  commit "feat(queue): a1"
  release --bump auto --yes >/dev/null
  commit "fix(main): later"
  release --bump auto --yes >/dev/null
  release --publish v0.4.0 >/dev/null
  assert_eq "$(gh_args)" "ARGS: v0.4.0 --title v0.4.0 --notes-file - --verify-tag --latest=false"
  assert_contains "$(cat "$GH_LOG")" "feat: a1"
  assert_not_contains "$(cat "$GH_LOG")" "later"
  assert_not_contains "$(cat "$GH_LOG")" "add the changelog config"
}

# A candidate promoted to final on its own commit, its release published once the final exists.
test_publish_a_candidate_after_its_final() {
  tag_main v0.3.0
  commit "feat(queue): a1"
  release --rc --bump auto --yes >/dev/null
  release --bump auto --yes >/dev/null
  release --publish v0.4.0-rc.1 >/dev/null
  assert_contains "$(cat "$GH_LOG")" "feat: a1"
}

# A push the origin refuses leaves no tag behind, so that the next run starts again.
test_a_refused_push_leaves_no_tag() {
  commit "feat(main): root"
  mkdir -p "$W/origin.git/hooks"
  printf '#!/bin/sh\nexit 1\n' >"$W/origin.git/hooks/pre-receive"
  chmod +x "$W/origin.git/hooks/pre-receive"
  assert_fails 1 release --bump auto --yes
  assert_eq "$(git tag)" ""
  rm "$W/origin.git/hooks/pre-receive"
  release --bump auto --yes >/dev/null
  assert_eq "$(origin_tags)" "v0.1.0"
}

test_publish_refuses_a_bad_tag() {
  tag_main v0.1.0
  local tag
  for tag in v1.2 v1.2.3-beta.1 v1.2.3-rc.0 1.2.3; do
    assert_fails 2 release --publish "$tag"
  done
  assert_fails 2 release --publish
  assert_fails 2 release --publish v0.1.0 --rc
  assert_fails 1 release --publish v9.9.9
  [ ! -e "$GH_LOG" ] || fail "a release was created"
}

test_publish_refuses_a_tag_off_main() {
  commit "feat(main): root"
  git switch -q -c side
  git commit -q --allow-empty -m "fix(main): side"
  git tag -a v0.9.0 -m v0.9.0
  git push -q origin refs/tags/v0.9.0
  assert_fails 1 release --publish v0.9.0
  assert_contains "$(cat "$W/err")" "main"
  [ ! -e "$GH_LOG" ] || fail "a release was created"
}

test_publish_refuses_a_red_ci() {
  commit "feat(main): root"
  release --bump auto --yes >/dev/null
  export FAKE_CI=failure
  assert_fails 1 release --publish v0.1.0
  [ ! -e "$GH_LOG" ] || fail "a release was created"
}

failed=0
for name in $(declare -F | awk '$3 ~ /^test_/ { print $3 }'); do
  set +e
  (
    set -e
    setup
    "$name"
  )
  status=$?
  set -e
  if [ "$status" = 0 ]; then
    echo "ok   $name"
  else
    echo "FAIL $name"
    failed=1
  fi
done
exit "$failed"
