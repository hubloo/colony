package guard

import (
	"fmt"
	"slices"
	"strings"
)

// vocabulary are the commands of colony.yaml that colony runs by their name (colony test); any
// other is an extra one (colony run <name>).
var vocabulary = []string{"build", "test", "test:e2e", "lint", "typecheck", "format", "check", "install"}

// colonyCommand is the colony command that runs a command of colony.yaml.
func colonyCommand(name string) string {
	if slices.Contains(vocabulary, name) {
		return "colony " + name
	}
	return "colony run " + name
}

// heavy refuses a call of a heavy tool, naming the command of colony.yaml that runs it.
func (j *judge) heavy(call heavyCall) {
	if j.collect {
		j.calls = append(j.calls, call)
		return
	}
	if j.refusal != nil || len(j.environments) == 0 {
		return
	}
	v := suggest(call, j.context.Commands)
	j.refusal = &v
}

// suggest names what runs a heavy call through Colony: the commands of colony.yaml that run the
// same work, or the one of the vocabulary that usually does when colony.yaml declares it, or the
// vocabulary itself when the guard does not know the commands of the repository.
func suggest(call heavyCall, commands []Command) Verdict {
	queued := call.what + " runs in the queue of Colony, sized to this Mac"
	names := covering(call, commands)
	switch {
	case len(names) > 0:
		instead := make([]string, 0, len(names))
		for _, n := range names {
			instead = append(instead, colonyCommand(n))
		}
		return Verdict{
			Rule:    RuleHeavyTool,
			Message: fmt.Sprintf("%s → %s (arguments after --)", queued, strings.Join(instead, " or ")),
			Instead: instead,
		}
	case len(commands) > 0:
		return Verdict{
			Rule: RuleHeavyTool,
			Message: fmt.Sprintf("%s, and no command of colony.yaml runs it: declare it under extra: in colony.yaml, "+
				"then run it with colony run <name>", queued),
		}
	case call.guess != "":
		instead := colonyCommand(call.guess)
		return Verdict{
			Rule: RuleHeavyTool,
			Message: fmt.Sprintf("%s → %s, or the command of colony.yaml that runs it (one it lacks goes under extra:, "+
				"then colony run <name>)", queued, instead),
			Instead: []string{instead},
		}
	default:
		return Verdict{
			Rule: RuleHeavyTool,
			Message: fmt.Sprintf("%s → colony run <name>, with the command of colony.yaml that runs it (one it lacks goes "+
				"under extra:)", queued),
		}
	}
}

// covering returns the commands of colony.yaml whose run line does the work of a call, or else the
// word of the vocabulary that usually does, when colony.yaml declares it.
func covering(call heavyCall, commands []Command) []string {
	var names []string
	for _, c := range commands {
		if slices.ContainsFunc(declaredCalls(c.Run), func(d heavyCall) bool { return d.key == call.key }) &&
			!slices.Contains(names, c.Name) {
			names = append(names, c.Name)
		}
	}
	if len(names) == 0 && call.guess != "" && slices.ContainsFunc(commands, func(c Command) bool { return c.Name == call.guess }) {
		names = append(names, call.guess)
	}
	return names
}

// declaredCalls returns the calls of heavy tools a run line of colony.yaml makes.
func declaredCalls(run string) []heavyCall {
	j := newJudge(Context{})
	j.collect = true
	j.script(run)
	return j.calls
}
