package vars_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/hubloo/colony/internal/vars"
)

func TestResolve(t *testing.T) {
	t.Parallel()
	v := vars.Values{"ports.http": "20000", "services.db.host": "postgres-18.acme.orb.local", "cpu": "4"}
	got, err := v.Resolve("http://localhost:${ports.http} ${services.db.host} --maxWorkers=${cpu} $HOME ${HOME} ${URL##*/}")
	require.NoError(t, err)
	assert.Equal(t, "http://localhost:20000 postgres-18.acme.orb.local --maxWorkers=4 $HOME ${HOME} ${URL##*/}", got, "the shell's own are left to it")

	_, err = v.Resolve("${ports.metro} and ${generated.X}")
	require.ErrorIs(t, err, vars.ErrUnresolved)
	assert.Contains(t, err.Error(), "${ports.metro}, ${generated.X}")
}

func TestASecretIsNoReference(t *testing.T) {
	t.Parallel()
	got, err := vars.Values{}.Resolve("${secrets.TOKEN}")
	require.NoError(t, err)
	assert.Equal(t, "${secrets.TOKEN}", got, "Colony keeps no secrets: the shell has it")
}

func TestEnv(t *testing.T) {
	t.Parallel()
	v := vars.Values{"ports.http": "20000"}
	lines, err := v.Env(map[string]string{"PORT": "${ports.http}", "MODE": "test"})
	require.NoError(t, err)
	assert.Equal(t, []string{"MODE=test", "PORT=20000"}, lines)

	_, err = v.Env(map[string]string{"URL": "${services.db.url}"})
	require.ErrorIs(t, err, vars.ErrUnresolved)
	assert.Contains(t, err.Error(), "URL: ")

	lines, err = v.EnvKnown(map[string]string{"PORT": "${ports.http}", "URL": "${services.db.url}"})
	require.NoError(t, err)
	assert.Equal(t, []string{"PORT=20000"}, lines, "what base/ lacks is left out")
}

func TestWith(t *testing.T) {
	t.Parallel()
	base := vars.Values{"cpu": "1", "env.name": "task_1"}
	merged := base.With(vars.Values{"cpu": "4"})
	assert.Equal(t, vars.Values{"cpu": "4", "env.name": "task_1"}, merged)
	assert.Equal(t, "1", base["cpu"], "the base is not changed")
	assert.Equal(t, vars.Values{"x": "y"}, vars.Values(nil).With(vars.Values{"x": "y"}))
}
