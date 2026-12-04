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

## Changelog and releases

git-cliff (`cliff.toml`, grouped by scope). Releases are tagged `vX.Y.Z` with
`chore(release): vX.Y.Z`: the tag is the version `go install github.com/hubloo/colony@latest`
installs.
