// Commit scopes.
//
// Structural scopes are computed from the repository layout, so they can never drift:
//   internal/<name>  -> "<name>"       Example: "feat(queue): admit a run when the budget allows"
//   pkg/<name>       -> "pkg/<name>"   Example: "refactor(pkg/kit): type the config loader"
//   main.go          -> "main"         Example: "feat(main): declare the version command"
// A new directory brings its scope with the commit that creates it.
import { readdirSync } from 'node:fs';

const dirs = (parent) => {
  try {
    return readdirSync(new URL(`./${parent}/`, import.meta.url), { withFileTypes: true })
      .filter((entry) => entry.isDirectory())
      .map((entry) => entry.name);
  } catch {
    return [];
  }
};

const structural = ['main', ...dirs('internal'), ...dirs('pkg').map((name) => `pkg/${name}`)];

const keywords = [
  'agents-md', // AGENTS.md. Example: "docs(agents-md): list the everyday commands"
  'ci', // .github/workflows. Example: "ci(ci): cache the go build"
  'conventions', // docs/conventions/. Example: "docs(conventions): describe the contract suites"
  'deps', // dependency bumps. Example: "chore(deps): bump cobra to 1.11"
  'docs', // docs/ outside the conventions. Example: "docs(docs): describe colony.yaml"
  'git', // .gitignore, .gitattributes. Example: "chore(git): ignore coverage output"
  'hooks', // git hooks: lefthook.yml. Example: "chore(hooks): lint go files on commit"
  'license', // LICENSE. Example: "docs(license): license under apache 2.0"
  'lint', // linter configuration. Example: "chore(lint): enable wrapcheck"
  'proto', // proto/, the schema of every message. Example: "feat(proto): add the run events"
  'readme', // README.md. Example: "docs(readme): describe the install"
  'release', // release tooling and changelog. Example: "feat(release): cut a release from main"
  'repo', // the repository as a whole (cross-cutting files)
  'test', // cross-cutting test tooling. Example: "test(test): add a fake git"
  'tooling', // Makefile, colony.yaml, scripts, package.json, dev tooling. Example: "chore(tooling): add make generate"
];

// The fixup!, squash! and amend! commits git commit --fixup and --squash write, for git rebase
// --autosquash to fold into the commit they fix. The commit-msg hook accepts them; CI refuses them
// in the commits of a pull request, since a rebase merge would put them on main.
const autosquash = /^(amend|fixup|squash)!/;
const ci = Boolean(process.env.CI) && process.env.CI !== 'false';

const generated = [
  /^Merge (branch|commit|pull request|remote-tracking branch|tag) /,
  /^(Revert|Reapply) /,
];

export default {
  extends: ['@commitlint/config-conventional'],
  defaultIgnores: !ci,
  ignores: generated.map((pattern) => (message) => pattern.test(message)),
  plugins: [
    {
      rules: {
        'autosquash-folded': ({ header }) => [
          !autosquash.test(header ?? ''),
          'fold it into the commit it fixes before pushing: git rebase --autosquash, then git push --force-with-lease',
        ],
      },
    },
  ],
  rules: {
    'scope-enum': [2, 'always', [...new Set([...structural, ...keywords])]],
    'scope-empty': [2, 'never'],
    'body-max-line-length': [0, 'always', 100],
    'autosquash-folded': [ci ? 2 : 0, 'always'],
  },
};
