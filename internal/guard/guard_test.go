package guard_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/hubloo/colony/internal/guard"
)

// maxDepth is how deep the guard follows commands nested in one another.
const maxDepth = 8

const (
	root = "/srv/colony"
	// env is an environment of a repository of Colony; other is another one of the same repository.
	env   = root + "/repos/golang/go/envs/fix-vet"
	other = root + "/repos/golang/go/envs/add-generics"
)

// in is the context of a command run in the environment, or in a folder of it.
func in(dir string, commands ...guard.Command) guard.Context {
	return guard.Context{Root: root, Home: "/home/dev", Dir: dir, Commands: commands}
}

func assertAllowed(t *testing.T, c guard.Context, commands ...string) {
	t.Helper()
	for _, command := range commands {
		v := guard.Check(command, c)
		assert.True(t, v.Allowed, "%q refused: %s (%s)", command, v.Message, v.Rule)
	}
}

func assertRefused(t *testing.T, c guard.Context, rule string, commands ...string) {
	t.Helper()
	for _, command := range commands {
		v := guard.Check(command, c)
		assert.False(t, v.Allowed, "%q allowed", command)
		assert.Equal(t, rule, v.Rule, "%q: %s", command, v.Message)
		assert.NotEmpty(t, v.Message, command)
	}
}

func TestOutsideAnEnvironmentEverythingIsAllowed(t *testing.T) {
	t.Parallel()
	for _, dir := range []string{"/home/dev/src/go", root, root + "/repos/golang/go/git", root + "/repos/golang/go/base", root + "/repos/golang/go/envs"} {
		assertAllowed(t, in(dir), "make test", "go test ./...", "git fetch", "git stash", "$TOOL test", "echo 'unterminated", "echo x > "+root+"/repos/golang/go/git/config")
	}
}

func TestAnEmptyCommandIsAllowed(t *testing.T) {
	t.Parallel()
	assertAllowed(t, in(env), "", "  ", "# a comment")
}

func TestAFolderOfAnEnvironmentIsInIt(t *testing.T) {
	t.Parallel()
	assertRefused(t, in(env+"/src/cmd/vet"), guard.RuleHeavyTool, "go test ./...")
	assertRefused(t, guard.Context{Root: root + "/", Home: "/home/dev", Dir: env + "/./src/../"}, guard.RuleHeavyTool, "make")
}

func TestACommandChangingToAnEnvironmentIsJudgedThere(t *testing.T) {
	t.Parallel()
	outside := in("/home/dev")
	assertRefused(t, outside, guard.RuleHeavyTool,
		"cd "+env+" && make test",
		"cd ~/x; cd "+env+"; go test ./...",
		"pushd "+env+" >/dev/null && cargo build",
		"cd /srv && cd colony/repos/golang/go/envs/fix-vet && make",
		"bash -c 'cd "+env+" && make'",
		"builtin cd "+env+" && make",
	)
	assertAllowed(t, outside, "cd /tmp && make", "cd \"$DIR\" && make", "cd - && make", "cd && make")
}

func TestTheHeavyToolsAreRefused(t *testing.T) {
	t.Parallel()
	assertRefused(t, in(env), guard.RuleHeavyTool,
		"make", "make test", "gmake -j8 build", "/usr/bin/make -C src lint",
		"go build ./...", "go test -race ./...", "go run ./cmd/dist", "go generate ./...", "go vet ./...",
		"go -C src test ./...",
		"golangci-lint run ./...", "golangci-lint fmt",
		"pnpm install", "pnpm test", "pnpm run lint", "npm ci", "npm test", "npm run build", "yarn", "yarn add react",
		"npx tsc --noEmit", "pnpx eslint .", "bun install", "bunx vitest", "bun run typecheck",
		"xcodebuild -scheme App test", "xcodebuild", "swift build", "swift test --parallel", "swift-build",
		"cargo build --release", "cargo +nightly test", "cargo clippy",
		"gradle assembleDebug", "./gradlew test", "android/gradlew lint",
		"docker build .", "docker compose up -d", "docker-compose run app", "docker run --rm alpine",
	)
}

func TestWhatIsNotHeavyRuns(t *testing.T) {
	t.Parallel()
	assertAllowed(t, in(env),
		"ls -la", "cat go.mod", "grep -rn Vet src", "sed -n 1,80p main.go", "find . -name '*.go'",
		"gh pr create --fill", "gh pr view 42 --json title", "gh api repos/golang/go/pulls",
		"git status", "git diff", "git add -A && git commit -m 'cmd/vet: fix'", "git commit --no-gpg-sign -m x",
		"git push origin HEAD", "git push --force-with-lease", "git rebase origin/master", "git worktree list",
		"echo hi > notes.txt", "sed -i '' 's/a/b/' main.go", "cat <<EOF > notes.md\nhi\nEOF", "tee out.txt < in.txt",
		"./scripts/check.sh", "bash scripts/check.sh", "sh -c 'echo ok'", "python3 tools/gen.py",
		"go version", "go env GOPATH", "go mod tidy", "go list ./...", "go doc fmt", "go tool cover -html=c.out",
		"make --version", "pnpm --version", "npm view react version", "npm ls", "cargo --version", "cargo tree",
		"xcodebuild -version", "xcodebuild -list", "swift package resolve", "swift --version",
		"docker ps", "docker logs app", "docker compose ps", "docker inspect app", "gradle --version",
		"golangci-lint version", "golangci-lint", "colony test", "colony run generate -- -v",
		"npm config get registry", "npm config list", "npm whoami", "npm audit", "pnpm audit --prod",
		"pnpm store path", "bun pm ls", "yarn config get npmRegistryServer", "npm ls --all",
		"docker image ls", "docker container ls -a", "docker system df", "docker volume ls", "docker stats --no-stream",
		"docker network ls", "docker context show", "gradle --stop", "./gradlew tasks", "./gradlew --status",
		"go test -h", "go build --help", "go vet -help", "swift test --list-tests", "swift build --help",
	)
	assertRefused(t, in(env), guard.RuleHeavyTool,
		"npm audit fix", "npm config set registry x", "pnpm store prune", "docker image build .", "docker system prune",
		"docker volume rm x", "./gradlew test --stacktrace", "swift test --parallel",
	)
}

func TestGitIsRedirected(t *testing.T) {
	t.Parallel()
	c := in(env)
	assertRefused(t, c, guard.RuleGitSync,
		"git fetch", "git fetch origin master", "git pull --rebase", "git -C src pull", "git --no-pager fetch",
		"git remote update", "git remote -v update origin",
	)
	assertRefused(t, c, guard.RuleGitStash, "git stash", "git stash push -m wip", "git stash pop", "git stash list")
	assertRefused(t, c, guard.RuleGitWorktree, "git worktree add ../x", "git worktree remove ../x")

	sync := guard.Check("git pull", c)
	assert.Equal(t, []string{"colony sync"}, sync.Instead)
	assert.Contains(t, sync.Message, "colony sync")
	assert.Contains(t, guard.Check("git stash", c).Message, "commit your work in progress")
	assert.Equal(t, []string{"colony env new"}, guard.Check("git worktree add x", c).Instead)
	assertAllowed(t, c, "git remote -v", "git remote add upstream https://github.com/golang/go", "git rebase -i main", "git bisect start")
}

func TestWhatGitRunsIsJudged(t *testing.T) {
	t.Parallel()
	c := in(env)
	assertRefused(t, c, guard.RuleHeavyTool,
		"git rebase -x 'make test' main", "git rebase --exec 'go test ./...' main", "git rebase --exec=make main",
		"git rebase -xmake main", "git bisect run make test", "git bisect run go test ./...",
		"git submodule foreach 'make lint'", "git submodule foreach --recursive make",
	)
	assertRefused(t, c, guard.RuleUnreadable, "git rebase -x \"$CMD\" main", "git bisect run \"$CMD\"")
	assertAllowed(t, c, "git rebase -x 'git log -1' main", "git bisect run ./check.sh", "git submodule foreach git status")
}

func TestTheSuggestionNamesTheVocabulary(t *testing.T) {
	t.Parallel()
	cases := map[string][]string{
		"go test ./...":       {"colony test"},
		"go build ./...":      {"colony build"},
		"go vet ./...":        {"colony lint"},
		"golangci-lint run":   {"colony lint"},
		"golangci-lint fmt":   {"colony format"},
		"make lint":           {"colony lint"},
		"pnpm install":        {"colony install"},
		"pnpm run typecheck":  {"colony typecheck"},
		"npx tsc --noEmit":    {"colony typecheck"},
		"pnpm test:e2e":       {"colony test:e2e"},
		"pnpm test:unit":      {"colony test"},
		"cargo check":         {"colony typecheck"},
		"xcodebuild test":     {"colony test"},
		"./gradlew assemble":  {"colony build"},
		"swift test":          {"colony test"},
		"go generate ./...":   nil,
		"docker build .":      nil,
		"make release-assets": nil,
	}
	for command, instead := range cases {
		v := guard.Check(command, in(env))
		assert.Equal(t, instead, v.Instead, command)
		assert.Contains(t, v.Message, "colony", command)
	}
	assert.Contains(t, guard.Check("go generate ./...", in(env)).Message, "colony run <name>")
}

func TestTheDeclaredCommandsAreNamed(t *testing.T) {
	t.Parallel()
	c := in(env,
		guard.Command{Name: "test", Run: "go test -race -p ${cpu} ./..."},
		guard.Command{Name: "lint", Run: "golangci-lint run ./... && go vet ./..."},
		guard.Command{Name: "build", Run: "make build"},
		guard.Command{Name: "generate", Run: "go generate ./... && pnpm exec oxfmt"},
		guard.Command{Name: "ci", Run: "make lint && go test -race ./..."},
		guard.Command{Name: "typecheck", Run: "pnpm tsc --noEmit"},
		guard.Command{Name: "web", Run: "cd web && bash -c 'pnpm vitest run'"},
	)
	cases := map[string][]string{
		"go test ./internal/vet -run TestX": {"colony test", "colony run ci"},
		"go vet ./cmd/...":                  {"colony lint"},
		"make build":                        {"colony build"},
		"go generate ./internal/...":        {"colony run generate"},
		"./node_modules/.bin/tsc":           {"colony typecheck"},
		"npx tsc":                           {"colony typecheck"},
		"pnpm vitest":                       {"colony run web"},
		// No run line does it, but colony.yaml declares the command of the vocabulary that usually does.
		"go build ./...":   {"colony build"},
		"cargo clippy":     {"colony lint"},
		"make lint":        {"colony run ci"},
		"docker build .":   nil,
		"go run ./cmd/api": nil,
	}
	for command, instead := range cases {
		assert.Equal(t, instead, guard.Check(command, c).Instead, command)
	}
	undeclared := guard.Check("docker build .", c)
	assert.Contains(t, undeclared.Message, "declare it under extra: in colony.yaml")
}

func TestBackslashEscapesAreReadAsTheShellDoes(t *testing.T) {
	t.Parallel()
	c := in(env)
	assertRefused(t, c, guard.RuleHeavyTool, `m\ake test`, `\make`, `ma""ke`, `m'a'ke`, `"make"`, `go te\st ./...`, `find . -ex\ec make \;`)
	assertRefused(t, c, guard.RuleGitSync, `git fe\tch`, `g\it pu\ll`, `git "fetch"`)
	assertRefused(t, c, guard.RuleGitStash, `git st'a'sh`)
}

func TestAnsiCQuotingIsDecoded(t *testing.T) {
	t.Parallel()
	c := in(env)
	assertRefused(t, c, guard.RuleHeavyTool, `$'make' test`, `$'\x6dake'`, `$'\155ake'`, `$'make'`, `go $'\x74est' ./...`)
	assertRefused(t, c, guard.RuleGitSync, `git $'\x66etch'`)
}

func TestVariablesUsedAsWords(t *testing.T) {
	t.Parallel()
	c := in(env)
	assertRefused(t, c, guard.RuleHeavyTool,
		"x=make; $x test",
		"x=ma; ${x}ke",
		"export T=make; \"$T\"",
		"a=mak; b=${a}e; $b",
		"IFS=,; x=make,test; $x",
		"{ma,ma}ke",
		"=make test",
		"x=test; go $x ./...",
	)
	assertRefused(t, c, guard.RuleGitSync, "g=git; s=fetch; $g $s")
	assertRefused(t, c, guard.RuleUnreadable,
		"$TOOL test",
		"\"$(echo make)\" test",
		"`echo make`",
		"x=ls; x=make; $x",
		"for t in ls make; do $t; done",
		"x=ls; read x <<< make; $x",
		"x=ls; printf -v x make; $x",
		"x=ls; ((x=1)); $x",
		"x=ls; declare -n r=x; r=make; $x",
		"${x:=make}; $x",
		"go $SUB ./...",
		"git $SUB",
		"a=(make test); \"${a[@]}\"",
		"\"$@\"",
	)
	assertAllowed(t, c, "x=ls; $x -la", "dir=src; ls $dir", "echo $HOME $PWD", "f=$(mktemp); echo hi > $f", "x=$(date); echo $x")
}

func TestFunctionsDoNotHideATool(t *testing.T) {
	t.Parallel()
	c := in(env)
	assertRefused(t, c, guard.RuleHeavyTool,
		"make() { echo hi; }; make",
		"function go { echo; }; go test ./...",
		"build() { make; }",
		"f() { go test ./...; }; f",
		"make() { echo; }; command make",
		"make() { echo; }; builtin make",
		"command -p make",
		"exec make",
		"git() { echo; }; command git status; make",
	)
	assertRefused(t, c, guard.RuleGitSync, "git() { command git fetch; }; git status")
	assertRefused(t, c, guard.RuleUnreadable, "retry() { \"$@\"; }; retry make")
	assertAllowed(t, c, "f() { ls; }; f", "command -v make", "command -V go", "command -pv make", "type make", "which go")
}

func TestRedirectionsToAFile(t *testing.T) {
	t.Parallel()
	c := in(env)
	assertRefused(t, c, guard.RuleSharedFolder,
		"echo x >&../../git/config",
		"echo x > ../../git/HEAD",
		"echo x >> "+root+"/colony/state.json",
		"ls &> ../add-generics/log",
		"echo x >| ../../base/go.mod",
		"echo x 2>&1 >&"+other+"/notes",
		"cat <> ../../git/index",
		"cp main.go "+other+"/main.go",
		"tee ../../git/hooks/pre-commit < hook.sh",
		"rm -rf ../../base",
		"sed -i '' 's/a/b/' ../../git/config",
		"exec > ../../logs/out",
		"echo x > ~/../../srv/colony/repos/golang/go/git/config",
		"cd .. && echo x > add-generics/f",
	)
	assertAllowed(t, c,
		"echo x >&2", "echo x 1>&2", "echo x >&-", "exec 3>&1", "echo x > out.log", "echo x >& out.log",
		"echo x > /tmp/out.log", "echo x > /dev/null", "cp "+other+"/main.go .", "cat ../../git/config",
		"echo x > \"$TMPDIR/x\"", "echo x > $(mktemp)",
	)
}

func TestTheVariablesOfGit(t *testing.T) {
	t.Parallel()
	c := in(env)
	assertRefused(t, c, guard.RuleGitEnvironment,
		"GIT_DIR=../../git git log",
		"export GIT_DIR=../../git; git status",
		"declare -x GIT_WORK_TREE="+other,
		"GIT_INDEX_FILE=/tmp/i git add .",
		"env GIT_DIR=../../git git log",
		"git --git-dir=../../git log",
		"git --work-tree "+other+" status",
		"local GIT_COMMON_DIR=x",
		"export GIT_DIR",
	)
	assertAllowed(t, c,
		"GIT_CONFIG_NOSYSTEM=1 git log", "GIT_CONFIG_GLOBAL=/dev/null git commit -m x",
		"export GIT_CONFIG_SYSTEM=/dev/null", "export -n GIT_DIR", "env GIT_CONFIG_GLOBAL=/dev/null git status",
	)
	assertRefused(t, c, guard.RuleGitConfig,
		"GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=alias.f GIT_CONFIG_VALUE_0=fetch git f",
		"export GIT_CONFIG_GLOBAL=/tmp/c",
		"git -c alias.f=fetch f",
		"git -c Alias.T='!make test' t",
		"git -c include.path=/tmp/c status",
		"git --config-env=alias.f=ALIAS f",
		"git --exec-path=/tmp/bin fetch",
		"GIT_EXEC_PATH=/tmp/bin git status",
	)
	assertRefused(t, c, guard.RuleUnreadable, "git -c \"$X\" status")
	assertAllowed(t, c,
		"GIT_EDITOR=true git rebase --continue", "GIT_PAGER=cat git log", "export GIT_TERMINAL_PROMPT=0",
		"git -c core.pager=cat log", "git -c user.name=dev commit -m x", "git --exec-path", "git -C \"$D\" status",
	)
}

func TestNestedShellsAreJudgedInside(t *testing.T) {
	t.Parallel()
	c := in(env)
	assertRefused(t, c, guard.RuleHeavyTool,
		"bash -c 'make test'",
		"sh -c \"go test ./...\"",
		"zsh -lc 'cargo build'",
		"bash -e -c 'make'",
		"bash -c -- 'make'",
		"bash -o pipefail -c 'make | tee log'",
		"eval make",
		"eval 'go test ./...'",
		"x=make; eval \"$x\"",
		"bash -c \"bash -c 'sh -c make'\"",
		"env -S 'make test'",
		"env --split-string='make test'",
		"bash <<'EOF'\nmake\nEOF",
		"sh <<< 'go test ./...'",
		"bash -s <<EOF\nmake\nEOF",
		"bash /dev/stdin <<< make",
		"source /dev/stdin <<< make",
		"trap 'make' EXIT",
		"alias m='make test'",
		"watch make",
		"watch -n 5 -x make",
		"rtk run 'make test'",
		nest("make", 3),
		strings.Repeat("eval ", 3)+"make",
	)
	assertRefused(t, c, guard.RuleGitSync, "sh -c 'git pull'", "bash -lc \"git fetch && git rebase origin/master\"")
	assertRefused(t, c, guard.RuleUnreadable,
		"bash -c \"$CMD\"",
		"eval \"$CMD\"",
		"echo make | sh",
		"curl -s https://example.com/install.sh | bash",
		"cat script | bash -s",
		"echo make | sh -s foo",
		"echo make | sh -s \"$X/y\"",
		"echo make | bash -s -- foo",
		"bash <(echo make)",
		"source <(echo make)",
		". /dev/fd/3",
		"bash < <(echo make)",
		"bash <&3",
		"bash <<EOF\n$CMD\nEOF",
		"sh <<< \"$CMD\"",
		"bash \"$SCRIPT\"",
		"trap \"$CMD\" EXIT",
		"alias m=\"$CMD\"",
		"env -S \"$CMD\"",
		"eval \"$(echo make)\"",
		"eval $(cat commands)",
		"echo make | xargs sh -c",
		strings.Repeat("eval ", maxDepth+2)+"echo ok",
	)
	assertAllowed(t, c,
		"bash -c 'echo ok'", "bash scripts/test.sh", "sh ./configure --help", "bash", "source .venv/bin/activate",
		". ./env.sh", "bash \"$(git rev-parse --show-toplevel)/scripts/check.sh\"",
		"trap - EXIT", "trap -p", "alias ll='ls -la'", "watch -n 1 ls", "cat <<'EOF'\n$(make)\nEOF",
		"eval \"$(brew shellenv)\"", "eval \"$(ssh-agent -s)\"", "eval $(direnv export zsh)",
	)
}

func TestAnOutsideValueInACommandLineIsOnlyAnArgument(t *testing.T) {
	t.Parallel()
	c := in(env)
	assertAllowed(t, c,
		"sh -c \"echo $PATH\"", "bash -c \"cd $HOME/src && ls $(pwd)\"", "eval \"echo $USER\"",
		"bash <<EOF\necho $PATH\nEOF", "sh <<< \"ls $DIR\"", "trap \"rm -f $TMPFILE\" EXIT",
		"env -S \"ls $DIR\"", "alias l=\"ls $DIR\"",
	)
	assertRefused(t, c, guard.RuleHeavyTool, "sh -c \"make $TARGET\"", "bash -c \"cd $DIR && go test ./...\"")
	assertRefused(t, c, guard.RuleUnreadable, "sh -c \"$CMD\"", "sh -c \"$CMD --flag\"", "bash -c \"$(cat cmd)\"")
}

// nest nests a command in bash -c, depth times.
func nest(command string, depth int) string {
	for range depth {
		command = "bash -c '" + strings.ReplaceAll(command, "'", `'\''`) + "'"
	}
	return command
}

func TestSubshellsPipelinesAndLists(t *testing.T) {
	t.Parallel()
	c := in(env)
	assertRefused(t, c, guard.RuleHeavyTool,
		"(make)", "(cd src && make)", "{ make; }", "ls | make", "ls |& make", "make | tail",
		"ls && make", "ls || make", "ls; make", "! make", "time make", "echo $(make)", "echo `make`",
		"diff <(make) a.txt", "cat > >(make)", "if make; then echo; fi", "if true; then make; else ls; fi",
		"while make; do :; done", "until false; do make; done", "for f in a; do make $f; done", "case x in x) make;; esac",
		"[[ $(make) ]]", "echo $(( $(make) + 1 ))", "x=$(go test ./...)", "local y=$(make)", "coproc make",
		"select x in a; do make; done", "for ((i=0; i<$(make); i++)); do :; done",
	)
}

func TestTheBackgroundIsJudged(t *testing.T) {
	t.Parallel()
	c := in(env)
	assertRefused(t, c, guard.RuleHeavyTool, "make &", "sleep 1 & go test ./...", "nohup make > log 2>&1 &", "(make &)", "make & disown")
	assertAllowed(t, c, "sleep 10 &", "tail -f log &")
}

func TestHereDocumentsAreJudged(t *testing.T) {
	t.Parallel()
	c := in(env)
	assertRefused(t, c, guard.RuleHeavyTool,
		"cat <<EOF\n$(make)\nEOF",
		"cat <<-EOF\n\t`go test ./...`\n\tEOF",
		"cat <<< \"$(make)\"",
		"bash <<EOF\nmake test\nEOF",
		"python3 - <<EOF\n$(make)\nEOF",
	)
	assertAllowed(t, c, "cat <<'EOF'\n$(make)\nEOF", "cat <<\"EOF\"\nmake\nEOF", "python3 - <<'EOF'\nimport os\nEOF")
}

func TestPrefixesRunTheirCommand(t *testing.T) {
	t.Parallel()
	c := in(env)
	assertRefused(t, c, guard.RuleHeavyTool,
		"sudo make install", "sudo -u root -E make", "nice -n 10 make", "nice -10 make", "nohup make",
		"timeout 300 go test ./...", "timeout -s KILL 5m make", "gtimeout 5 make", "/usr/bin/time -p make",
		"caffeinate -i make", "arch -arm64 make", "stdbuf -oL make", "env make", "env -i PATH=/bin make",
		"env -u HOME -C src make", "xargs make < targets", "find . -name Makefile -execdir make \\;",
		"find . -exec ls {} \\; -exec make {} +", "xcrun xcodebuild test", "xcrun --sdk iphoneos swift build",
		"go tool golangci-lint run", "go tool github.com/golangci/golangci-lint/v2/cmd/golangci-lint run",
		"rtk go test ./...", "rtk proxy make", "rtk err cargo build", "noglob make", "nocorrect make", "- make",
		"script -q /dev/null make", "unbuffer make", "chronic make", "doas make", "exec -a x make",
		"timeout \"$T\" make",
		"corepack pnpm install", "corepack yarn test", "mise exec -- make", "mise x node@22 -- npm test",
		"mise exec -c 'make test'", "direnv exec . make", "direnv exec /tmp/x go test ./...",
		"sh ./gradlew build", "bash android/gradlew test", "sh \"$ROOT/gradlew\" assemble",
		"tmux new -d 'make test'", "tmux new-session -d -s dev make", "tmux split-window -h 'go test ./...'",
		"tmux send-keys -t dev 'make test' Enter", "tmux send-keys -t dev make Space test C-m",
		"./node_modules/.bin/vitest run", "node_modules/.bin/eslint .", "node node_modules/.bin/tsc --noEmit",
		"node --inspect ./node_modules/.bin/jest",
	)
	assertRefused(t, c, guard.RuleUnreadable,
		"xargs -I{} {} < commands", "xargs -I % sh -c % < commands", "xargs -i {}", "find . -exec {} \\;",
		"sudo \"$CMD\"", "find . -exec sh -c {} \\;",
	)
	assertAllowed(t, c,
		"corepack enable", "mise ls", "mise exec node@22", "direnv allow", "tmux ls", "tmux attach -t dev",
		"tmux send-keys -t dev C-c", "node script.js", "node -e 'console.log(1)'",
		"sudo ls", "env", "env | grep PATH", "xargs < list", "xargs echo < list", "find . -exec grep -l x {} +",
		"xcrun -f swift", "xcrun --show-sdk-path", "rtk gain", "rtk git status",
		"timeout 5 ls", "nice ls", "command -v make", "exec 2>/dev/null", "caffeinate -t 10",
	)
}

func TestWhatCannotBeReadIsRefused(t *testing.T) {
	t.Parallel()
	c := in(env)
	for _, command := range []string{"echo 'unterminated", "a && && b", "make (", "cat <<EOF\nno end"} {
		v := guard.Check(command, c)
		assert.False(t, v.Allowed, command)
		assert.Contains(t, []string{guard.RuleSyntax, guard.RuleUnreadable}, v.Rule, command)
		assert.NotEmpty(t, v.Message, command)
	}
	assertRefused(t, c, guard.RuleUnreadable, "${CMD}", "$(which make) test", "go $(echo test)", "cargo \"$SUB\"", "docker $SUB", "pnpm $SCRIPT")
}

func TestZshCommandsAreRead(t *testing.T) {
	t.Parallel()
	c := in(env)
	assertRefused(t, c, guard.RuleHeavyTool, "print -l ${(f)x}; make", "make &|")
	assertAllowed(t, c, "print -l ${(f)x}", "ls **/*.go(.)")
}

func TestTheDevicesAndTheDevServersGoThroughColony(t *testing.T) {
	t.Parallel()
	assertRefused(t, in(env), guard.RuleDevice,
		"simctl list", "xcrun simctl boot 'iPhone 17'", "xcrun simctl list", "adb devices", "emulator -list-avds",
		"maestro test flow.yaml", "~/Library/Android/sdk/platform-tools/adb install app.apk",
	)
	assertRefused(t, in(env), guard.RuleDevServer,
		"pnpm dev", "pnpm run dev:web", "npm start", "yarn serve", "bun run preview", "npx vite", "pnpm exec next dev",
		"npx expo start", "npx react-native start", "pnpm exec webpack serve", "./node_modules/.bin/vite",
	)
	assertAllowed(t, in(env),
		"adb --version", "adb version", "adb help", "maestro --version", "maestro -v", "emulator -version",
		"simctl help", "xcrun simctl list devicetypes", "xcrun simctl list -j runtimes",
		"npx expo start --help", "pnpm dev --help", "npx vite --version", "pnpm exec next dev -h",
	)
	assertRefused(t, in(env), guard.RuleDevice, "xcrun simctl list devices", "xcrun simctl list -j", "simctl list pairs")
	device := guard.Check("adb shell input tap 1 2", in(env))
	assert.Equal(t, []string{"colony device"}, device.Instead)
	assert.Contains(t, device.Message, "colony device")
	server := guard.Check("pnpm dev", in(env))
	assert.Equal(t, []string{"colony start"}, server.Instead)
	assertRefused(t, in(env), guard.RuleHeavyTool,
		"npx vite build", "npx next build", "pnpm build", "make dev", "cargo run --bin serve", "swift run start",
	)
}
