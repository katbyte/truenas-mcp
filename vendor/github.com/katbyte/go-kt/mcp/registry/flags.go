package registry

import (
	"fmt"

	"github.com/spf13/pflag"
)

// Flags adds the settings every server shares for which tools a session gets. They fill sel once the command line is read (and settings.Load
// has filled the rest). toolsets is the server's own words for --toolsets: its sets, and which load when none is named.
func Flags(flags *pflag.FlagSet, sel *Selection, toolsets string) {
	flags.BoolVar(&sel.EnableWrite, "enable-write", false, "register the tools that change something; without it every tool only reads")
	flags.BoolVar(&sel.EnableDelete, "enable-delete", false, "register the tools that delete as well; needs --enable-write")
	flags.BoolVar(&sel.Ask, "ask", false, "ask the person at the client before each call of a tool that changes or deletes, refusing a client that cannot ask; needs --enable-write")
	flags.StringSliceVar(&sel.Toolsets, "toolsets", nil, toolsets)
	flags.StringSliceVar(&sel.Allow, "allow-tools", nil, "tools to register by name, by a pattern with one * at either end, or the essential preset: added to the --toolsets given, or with no --toolsets the only tools registered")
	flags.StringSliceVar(&sel.Deny, "deny-tools", nil, "never register these tools, named the same way; it is how a toolset is narrowed")
}

// Check refuses a choice that contradicts itself, in the words of the flags and of the server's environment, whose names start with envPrefix
// ("DOCKHAND"): deletes or asking with writes off. A server calls it before it connects to anything.
func (s Selection) Check(envPrefix string) error {
	switch {
	case s.EnableDelete && !s.EnableWrite:
		return fmt.Errorf("--enable-delete needs --enable-write (%s_ENABLE_WRITE=true) beside it: a delete is a change, and no change is made without that", envPrefix)
	case s.Ask && !s.EnableWrite:
		return fmt.Errorf("--ask needs --enable-write (%s_ENABLE_WRITE=true) beside it: with nothing changed there is nothing to ask about", envPrefix)
	}

	return nil
}

// WithDefaultSets is the selection with the sets a server loads when it is told nothing: they are used only when neither a toolset nor an allow
// list was given. An allow list alone is the whole choice, and the default sets are not put beside it.
func (s Selection) WithDefaultSets(sets ...string) Selection {
	if len(entries(s.Toolsets)) == 0 && len(entries(s.Allow)) == 0 {
		s.Toolsets = sets
	}

	return s
}
