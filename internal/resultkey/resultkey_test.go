package resultkey_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/resultkey"
)

func TestTheKeyFollowsWhatTheCommandReads(t *testing.T) {
	t.Parallel()
	files := map[string]string{"a.go": "h1", "web/app.ts": "h2", "colony.yaml": "h3"}
	in := resultkey.Input{File: []byte("version: 1\n"), Name: "lint", Toolchains: map[string]string{"go": "1.27.1"}}
	goOnly := func(path string) bool { return filepath.Ext(path) == ".go" }
	first, firstGo := resultkey.Key(in, files, nil), resultkey.Key(in, files, goOnly)
	assert.Len(t, first, 64)

	other := func(change func(*resultkey.Input)) string {
		changed := in
		change(&changed)
		return resultkey.Key(changed, files, nil)
	}
	assert.Equal(t, first, resultkey.Key(in, map[string]string{"colony.yaml": "h3", "web/app.ts": "h2", "a.go": "h1"}, nil),
		"the same files, whatever their order")
	assert.NotEqual(t, first, other(func(i *resultkey.Input) { i.Name = "typecheck" }), "another command")
	assert.NotEqual(t, first, other(func(i *resultkey.Input) { i.Args = []string{"./a"} }), "other arguments")
	assert.NotEqual(t, first, other(func(i *resultkey.Input) { i.File = []byte("version: 1\n# changed\n") }), "another colony.yaml")
	assert.NotEqual(t, first, other(func(i *resultkey.Input) { i.Toolchains = map[string]string{"go": "1.27.2"} }), "another toolchain")
	assert.NotEqual(t, first, other(func(i *resultkey.Input) { i.Passed = []string{"KEY=ab"} }), "a variable passed")
	assert.NotEqual(t, first, other(func(i *resultkey.Input) { i.Extra = []string{"changed=a.go"} }), "other changed files")
	assert.NotEqual(t, first, other(func(i *resultkey.Input) { i.Trusted = true }), "base/ apart from the environments")
	assert.NotEqual(t, other(func(i *resultkey.Input) { i.Args = []string{"a", "b"} }),
		other(func(i *resultkey.Input) { i.Args = []string{"a b"} }), "the arguments are told apart")
	assert.Equal(t, other(func(i *resultkey.Input) { i.Passed = []string{"A=1", "B=2"} }),
		other(func(i *resultkey.Input) { i.Passed = []string{"B=2", "A=1"} }), "the variables in any order")

	assert.NotEqual(t, first, resultkey.Key(in, map[string]string{"a.go": "h1", "web/app.ts": "changed", "colony.yaml": "h3"}, nil),
		"a file changed")
	assert.Equal(t, firstGo, resultkey.Key(in, map[string]string{"a.go": "h1", "web/app.ts": "changed"}, goOnly), "not one of its inputs")
	assert.NotEqual(t, firstGo, resultkey.Key(in, map[string]string{"web/app.ts": "h2"}, goOnly), "a file deleted")
}

func TestTheSecretIsMadeOnceAndKeptForItsOwner(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "colony")
	secrets := make([]resultkey.Secret, 8)
	var wg sync.WaitGroup
	for i := range secrets {
		wg.Go(func() {
			s, err := resultkey.LoadSecret(dir)
			assert.NoError(t, err)
			secrets[i] = s
		})
	}
	wg.Wait()
	values := map[string]string{"PAYMENTS_TEST_KEY": "fake-key-value"}
	want := secrets[0].Passed([]string{"PAYMENTS_TEST_KEY"}, values)
	for _, s := range secrets {
		assert.Equal(t, want, s.Passed([]string{"PAYMENTS_TEST_KEY"}, values), "every service keeps the one written first")
	}
	info, err := os.Stat(filepath.Join(dir, resultkey.SecretFile))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "nothing left aside")

	again, err := resultkey.LoadSecret(dir)
	require.NoError(t, err)
	assert.Equal(t, want, again.Passed([]string{"PAYMENTS_TEST_KEY"}, values), "read again")
	elsewhere, err := resultkey.LoadSecret(t.TempDir())
	require.NoError(t, err)
	assert.NotEqual(t, want, elsewhere.Passed([]string{"PAYMENTS_TEST_KEY"}, values), "another root, another secret")

	require.NoError(t, os.Chmod(filepath.Join(dir, resultkey.SecretFile), 0o644))
	_, err = resultkey.LoadSecret(dir)
	require.NoError(t, err)
	info, err = os.Stat(filepath.Join(dir, resultkey.SecretFile))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "put back for its owner alone")
}

func TestAFingerprintHoldsNoValue(t *testing.T) {
	t.Parallel()
	s, err := resultkey.LoadSecret(t.TempDir())
	require.NoError(t, err)
	passed := s.Passed([]string{"API_KEY", "EMPTY", "ABSENT"}, map[string]string{"API_KEY": "fake-key-value", "EMPTY": ""})
	require.Len(t, passed, 3)
	assert.True(t, strings.HasPrefix(passed[0], "API_KEY="))
	assert.NotContains(t, passed[0], "fake-key-value")
	assert.True(t, strings.HasPrefix(passed[1], "EMPTY="), "an empty value is passed")
	assert.Equal(t, "ABSENT", passed[2], "one the caller has not")
	assert.NotEqual(t, passed[0], s.Passed([]string{"API_KEY"}, map[string]string{"API_KEY": "fake-key-other"})[0])
	assert.NotEqual(t, strings.TrimPrefix(passed[0], "API_KEY="),
		strings.TrimPrefix(s.Passed([]string{"OTHER"}, map[string]string{"OTHER": "fake-key-value"})[0], "OTHER="),
		"the same value under another name")
	assert.False(t, s.IsZero())
	assert.True(t, resultkey.Secret{}.IsZero(), "loaded from no file")
	assert.Equal(t, "[secret]", s.String())
	assert.Equal(t, "[secret]", fmt.Sprintf("%v %+v %#v", s, s, s)[:8])
	assert.NotContains(t, fmt.Sprintf("%v %+v %#v %s", s, s, s, s), "\\x")
}

func TestASecretFileThatIsNoneIsRefused(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, resultkey.SecretFile), []byte("short"), 0o600))
	_, err := resultkey.LoadSecret(dir)
	require.ErrorIs(t, err, resultkey.ErrInvalidSecret)

	link := t.TempDir()
	require.NoError(t, os.Symlink(filepath.Join(dir, resultkey.SecretFile), filepath.Join(link, resultkey.SecretFile)))
	_, err = resultkey.LoadSecret(link)
	require.ErrorIs(t, err, resultkey.ErrInvalidSecret, "a link is no secret")

	blocked := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(blocked, nil, 0o600))
	_, err = resultkey.LoadSecret(filepath.Join(blocked, "colony"))
	require.Error(t, err)
}
