package command

import (
	"reflect"
	"strings"
	"testing"

	"github.com/juanfont/headscale/cmdline"
	clientv0 "github.com/juanfont/headscale/gen/client/headscale/v0"
	"github.com/stretchr/testify/require"
)

// KitModel is the kit's tree of thirteen commands, built with this builder:
// a kit row that names a command the real tree lacks waits for it. Its
// nodes list is the one of hs, so the kit's rows on columns run on
// Headscale's own columns.
func KitModel(tb testing.TB, hs *Tree) *Tree {
	tb.Helper()

	list := hs.leaves["nodes list"]
	require.NotNil(tb, list, "Headscale has no nodes list")

	t, err := build(
		"headscale",
		"Headscale control server",
		corpusAliases(),
		nil,
		kitTree(list)...)
	require.NoError(tb, err)

	return t
}

// Outcome is what the builder makes of argv, as the kit compares it.
func Outcome(t *Tree, argv []string) string { return outcome(t, argv).String() }

// Valid is the mistake Run finds in argv before any call: the parser's,
// the builder's, or a value that its type refuses. nil for a line that
// would run, and for help.
func Valid(t *Tree, argv []string) error {
	line, step, err := t.check(argv)
	if err != nil || step != stepRun {
		return err
	}

	return t.leaves[strings.Join(line.Command.Path, " ")].valid(line)
}

// Want writes an expected outcome as Outcome writes one.
func Want(
	kind string,
	path, args []string,
	flags map[string][]string,
	word string,
) string {
	return result{kind: kind, path: path, args: args, flags: flags, word: word}.String()
}

// Golden compares got with the record at path.
func Golden(tb testing.TB, path, got string) {
	tb.Helper()
	golden(tb, path, got)
}

// Paths is every command and group of the tree, by path.
func Paths(t *Tree) []string {
	var (
		out  []string
		walk func(*cmdline.Info)
	)

	walk = func(c *cmdline.Info) {
		if len(c.Path) > 0 {
			out = append(out, strings.Join(c.Path, " "))
		}

		for _, s := range c.Commands {
			walk(s)
		}
	}
	walk(t.parser.Root())

	return out
}

// Selector is a word of a line in the position of a stored credential,
// with the kind of that credential: "auth key", "API key" or "OAuth client".
type Selector struct{ Kind, Word string }

// CredentialSelectors are the words of argv in the argument positions that
// name a stored credential, as the tree reads the line; none for a line it
// refuses.
func CredentialSelectors(t *Tree, argv []string) []Selector {
	line, _, err := t.check(argv)
	if err != nil {
		return nil
	}

	kinds := map[reflect.Type]string{
		reflect.TypeFor[clientv0.AuthKey]():     "auth key",
		reflect.TypeFor[clientv0.APIKey]():      "API key",
		reflect.TypeFor[clientv0.OAuthClient](): "OAuth client",
	}

	var out []Selector

	for i, a := range line.Command.Args {
		if kind, ok := kinds[a.Type]; ok && i < len(line.Args) {
			out = append(out, Selector{kind, line.Args[i]})
		}
	}

	return out
}

// Texts is every text a person wrote for the help and the reference page:
// the root's line, the help of each group and command, its long text and
// examples, and the help of each flag, argument and column.
func Texts(t *Tree) []string {
	out := []string{t.short}

	var walk func(*cmdline.Info)

	walk = func(c *cmdline.Info) {
		out = append(out, c.Help)

		for _, f := range c.Flags {
			out = append(out, f.Help)
		}

		for _, a := range c.Args {
			out = append(out, a.Help)
		}

		if l, ok := t.leaves[strings.Join(c.Path, " ")]; ok {
			out = append(out, l.long, l.noRows, l.filter)
			out = append(out, l.example...)

			for _, ci := range l.info {
				out = append(out, ci.Help)
			}
		}

		for _, s := range c.Commands {
			walk(s)
		}
	}
	walk(t.parser.Root())

	return out
}

// Defaults is the "(default …)" the help appends for each flag of the tree
// that has a default.
func Defaults(t *Tree) []string {
	var (
		out  []string
		walk func(*cmdline.Info)
	)

	walk = func(c *cmdline.Info) {
		for _, f := range c.Flags {
			if f.Default != "" {
				out = append(out, " (default "+f.Default+")")
			}
		}

		for _, s := range c.Commands {
			walk(s)
		}
	}
	walk(t.parser.Root())

	return out
}
