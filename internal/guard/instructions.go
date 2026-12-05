package guard

import (
	"strings"
)

// instructions is the paragraph of Instructions, its code quoted with ' for the backquotes of
// Markdown, which a raw string cannot hold; {refused} lists what the guard refuses.
const instructions = `## Colony

This repository runs through Colony: each agent works in an environment of its own (a worktree of
one clone every environment shares, its installs ready), and the installs, builds and tests of
every agent go through one queue sized to this Mac. In an environment ('colony env show' says which
one you are in):

- Run the commands of colony.yaml through Colony: 'colony test', 'colony lint',
  'colony typecheck', 'colony build', 'colony format', 'colony install', and 'colony check' before
  you push; 'colony run <name>' runs one declared under 'extra:'. Arguments for the command go
  after '--'.
- A heavy command that colony.yaml does not declare yet goes under 'extra:' in colony.yaml, then
  'colony run <name>'.
- Start the processes of colony.yaml, a dev server among them, with 'colony start'; lease, open
  and drive a simulator or an emulator with 'colony device' (lease, open, ui, tap, shot).
- Fetch with 'colony sync', then rebase onto the default branch of origin: the clone is shared.
- Commit work in progress rather than stash it: the stash is shared too. Your environment is your
  worktree: never 'git worktree'.

In an environment, the guard of Colony refuses {refused}, 'git fetch', 'git pull', 'git stash'
and 'git worktree', and says what to run instead. Everything else runs as usual: 'gh',
'git commit' and 'git push', scripts, reading and writing files.
`

// Instructions returns the paragraph to put in what an agent reads (AGENTS.md, or what its agent
// reads instead) so that it goes through Colony. It names what the guard refuses from the tables
// the guard judges with.
func Instructions() string {
	labels := make([]string, 0, len(families)+len(pendings))
	for _, f := range families {
		labels = append(labels, f.label)
	}
	for _, p := range pendings {
		if p.on {
			labels = append(labels, p.label)
		}
	}
	text := strings.Replace(instructions, "{refused}", strings.Join(labels, ", "), 1)
	paragraphs := strings.Split(text, "\n\n")
	last := len(paragraphs) - 1
	paragraphs[last] = wrap(paragraphs[last], 100) + "\n"
	return strings.ReplaceAll(strings.Join(paragraphs, "\n\n"), "'", "`")
}

// wrap fills lines of at most width characters with the words of a paragraph.
func wrap(line string, width int) string {
	var b strings.Builder
	column := 0
	for _, word := range strings.Fields(line) {
		switch {
		case column == 0:
		case column+1+len(word) > width:
			b.WriteString("\n")
			column = 0
		default:
			b.WriteString(" ")
			column++
		}
		b.WriteString(word)
		column += len(word)
	}
	return b.String()
}
