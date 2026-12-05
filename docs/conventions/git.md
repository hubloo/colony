# Git

## Branches

`feat|fix|chore|refactor|test|docs/<kebab-case>`, from an up-to-date `main`. Worktrees live in
`.worktrees/`.

## Commits

- Conventional commits, enforced by commitlint: `type(scope): subject`.
- A scope is mandatory. Structural scopes come from the directories (`internal/<name>` → `<name>`,
  `pkg/<name>` → `pkg/<name>`) and from `main.go` → `main`; keywords are listed and commented in
  `commitlint.config.mjs`.
- Subject in English, imperative mood, lowercase, no trailing period.
- One concern per commit; generated files (mocks, generated code) go in their own commit.
- Review feedback is folded into the commit it fixes: `git commit --fixup <sha>`, then
  `git rebase --autosquash origin/main`, then `git push --force-with-lease` (never on `main`).
- `main` has a linear history (rebase merges only).

## Pull requests

- Every change reaches `main` through a pull request, merged by rebase once CI is green; the branch
  is deleted afterwards.
- The description says what changes and why, and how it was tested.
- The repository is public: every pull request is reviewed for names as well, against a list of
  private names kept outside the repository, so that none slips into the code, the docs, the tests
  or the history.

## Never

- Force-push `main`.
- Mention Claude or any AI in commits, PR titles and descriptions, or code.
- Commit `docs/superpowers/` or `.superpowers/`.
- Write a private name in a commit, a branch or a pull request.

## Releases

- A release is a tag of the tip of `origin/main`, and nothing else: no release commit and no
  `CHANGELOG.md`, since `main` only takes pull requests. Its notes are its GitHub Release.
- A final release is `vX.Y.Z`, the version `go install github.com/hubloo/colony@latest` installs. A
  candidate is `vX.Y.Z-rc.N`: a pre-release, never the latest, installed by name. `@latest` skips
  the candidates once a final release exists; before the first one, Go takes the highest
  candidate. A final release may come without a candidate.
- `scripts/release.sh` cuts it, from any branch or environment. In a terminal it asks for a
  candidate or a final release, then the bump (the one git-cliff reads from the commits first),
  shows the notes and asks to confirm. Without a terminal, its options answer:

  ```sh
  scripts/release.sh --bump auto --dry-run   # the version and the notes, nothing tagged
  scripts/release.sh --bump auto --yes       # tag and push
  scripts/release.sh --rc --bump auto --yes  # a candidate
  ```

- It refuses a commit whose CI is not green, a commit already released, and a tag that exists.
- The tag pushed, the release workflow (`.github/workflows/release.yml`) runs
  `scripts/release.sh --publish <tag>`: it checks again that the tag is on `main` and its CI green,
  then creates the GitHub Release.
- The version and the notes always run from the last final release, so that the candidates never
  cut the notes of the final one: git-cliff (`cliff.toml`, grouped by scope) sees the final tags
  alone, and the script gives it the range since the last of them. In `0.x`, a breaking change
  bumps the minor.
