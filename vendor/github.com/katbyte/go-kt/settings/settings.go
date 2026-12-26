// Package settings fills a tool's flags from everywhere a setting can come from: the command line, the environment and one settings file. A tool
// declares plain flags, calls Flags before they are read from the command line and Load after, and then reads its own variables.
//
// A flag typed on the command line wins, then the environment, then the file. The environment names a flag in capitals behind the tool's prefix,
// DOCKHAND_AUTH_TOKEN for --auth-token. The file is the one in the home folder, or the one --config names and no other; no file is looked for
// in the folder the tool is started from, so nothing left in a project can say where a token goes.
//
// How much is logged is a setting too, --log, set for the whole process. Flags sets it from the LOG variable at once, so a tool's first lines are
// written at the level asked and its main sets no level, and Load sets it from wherever it was given. Only Load reads --log and the file, so a
// command calls Load before its first line or they come too late for it. A tool that sets the level its own way turns all of this off with
// From.OwnLog.
//
// It stands in for spf13/viper, which the tools used before and each had to work around. That choice is for now: look at it again if the file
// needs more than NAME=value lines, or the reading here grows past what it saves.
package settings

import (
	"bufio"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/katbyte/go-kt/clog"
	"github.com/katbyte/go-kt/internal/logenv"
	"github.com/sirupsen/logrus"
	"github.com/spf13/pflag"
)

// ConfigFlag is the flag that names a settings file to read in place of the one in the home folder.
const ConfigFlag = "config"

// LogFlag is the flag that says how much is logged: info, debug or trace, and warnings alone when it is not given.
const LogFlag = "log"

// levels are the words --log takes, as a refusal names them.
const levels = "error, warn, info, debug or trace"

// level is how much to log, as a flag takes it: nothing until it is set, and then a word the log knows.
type level string

func (l *level) String() string { return string(*l) }

func (*level) Type() string { return "level" }

func (l *level) Set(value string) error {
	if _, err := logrus.ParseLevel(value); err != nil {
		return errors.New("it takes " + levels)
	}
	*l = level(strings.ToLower(value))

	return nil
}

// From says where a tool's settings come from besides its flags.
type From struct {
	// Prefix starts the tool's environment variables, "DOCKHAND" for DOCKHAND_AUTH_TOKEN
	Prefix string
	// File is the settings file's name in the home folder, ".dockhand-mcp"
	File string

	// OwnLog says the tool sets how much it logs by itself: no --log is added, the LOG variable is not read and the level is left alone
	OwnLog bool

	// Getenv and Home stand in for the environment and the home folder in a test, so none has to change the real ones
	Getenv func(name string) (value string, set bool)
	Home   string
}

// EnvName is the environment variable a flag is read from, DOCKHAND_AUTH_TOKEN for auth-token.
func (f From) EnvName(flag string) string {
	return f.Prefix + "_" + strings.ToUpper(strings.ReplaceAll(flag, "-", "_"))
}

// Flags adds --config and --log to a tool's flags, to be called before they are read from the command line. It sets how much is logged from the
// LOG variable as it does, for what is logged before Load. A word there that is no level is left for Load to refuse, once, so a tool that also
// calls clog.SetLevelFromEnv, which would say it a second time, panics. A tool that means to set the level itself says so with From.OwnLog.
func Flags(flags *pflag.FlagSet, from From) {
	flags.String(ConfigFlag, "", fmt.Sprintf("read settings from this file and not ~/%s (%s)", from.File, from.EnvName(ConfigFlag)))
	if from.OwnLog {
		return
	}

	flags.Var(new(level), LogFlag, fmt.Sprintf("how much to log: info, debug or trace; warnings and errors alone unless given (%s)", from.EnvName(LogFlag)))

	variable := from.EnvName(LogFlag)
	if clogs := logenv.Clog.Load(); clogs != nil {
		panic(logenv.Both(*clogs, variable))
	}
	logenv.Settings.Store(&variable)

	if from.Getenv == nil {
		from.Getenv = os.LookupEnv
	}
	if asked, _ := from.Getenv(variable); asked != "" {
		if _, err := logrus.ParseLevel(asked); err == nil {
			clog.SetLevel(asked)
		}
	}
}

// Load fills every flag not typed on the command line from the environment, or else from the settings file, to be called once the command line
// is read with the flags that hold every setting the tool has. A name in the file that is no setting stops it, and so does a value a flag does
// not take, saying which and where it came from, and never the value. Changed still says only what was typed.
func Load(flags *pflag.FlagSet, from From) error {
	if from.Getenv == nil {
		from.Getenv = os.LookupEnv
	}

	inFile, err := from.read(flags)
	if err != nil {
		return err
	}

	// the file is the tool's own, so a name in it that is no setting is a mistake, and one that would otherwise do nothing and say nothing. The
	// environment is left alone: other programs and a tool's own tests put names behind the same prefix
	var failed []string
	for _, name := range slices.Sorted(maps.Keys(inFile.values)) {
		if flag := flags.Lookup(name); flag == nil || name == ConfigFlag {
			failed = append(failed, fmt.Sprintf("%s in %s names no setting", from.fileKey(name), inFile.path))
		}
	}

	flags.VisitAll(func(flag *pflag.Flag) {
		if flag.Changed || flag.Name == ConfigFlag {
			return
		}

		// a variable set to nothing is one not set, as a compose file passes a setting nobody gave
		source := from.EnvName(flag.Name)
		value, given := from.Getenv(source)
		if !given || value == "" {
			if value = inFile.values[key(flag.Name)]; value == "" {
				return
			}
			source = fmt.Sprintf("%s in %s", from.fileKey(flag.Name), inFile.path)
		}

		if err := set(flag, value); err != nil {
			failed = append(failed, fmt.Sprintf("%s is not a value --%s takes: it takes %s", source, flag.Name, kind(flag)))
		}
	})

	// how much is logged is the process's, so it is set here and no tool has to
	if log := flags.Lookup(LogFlag); log != nil && log.Value.String() != "" && !from.OwnLog {
		clog.SetLevel(log.Value.String())
	}

	// everything wrong is said at once, on one line: a tool logs an error as one
	if len(failed) > 0 {
		return errors.New(strings.Join(failed, "; "))
	}

	return nil
}

// fileKey is a flag as a settings file writes it, AUTH_TOKEN for auth-token.
func (f From) fileKey(flag string) string {
	return strings.TrimPrefix(f.EnvName(flag), f.Prefix+"_")
}

// key is a setting's name as every spelling of it is compared: auth-token, AUTH_TOKEN and auth_token are one.
func key(name string) string {
	return strings.ToLower(strings.ReplaceAll(name, "_", "-"))
}

// kind is what a flag takes, in a few words.
func kind(flag *pflag.Flag) string {
	switch t := flag.Value.Type(); t {
	case "bool":
		return "true or false"
	case "stringSlice":
		return "a list with commas between"
	case "duration":
		return "a length of time, as 30s or 5m"
	case "int", "int64", "uint", "uint64":
		return "a whole number"
	case "level":
		return levels
	default:
		return "a " + t
	}
}

// set gives a flag a value from outside the command line. A list has the spaces around its commas taken off, so "core, jobs" names jobs.
func set(flag *pflag.Flag, value string) error {
	if flag.Value.Type() == "stringSlice" {
		parts := strings.Split(value, ",")
		for i, part := range parts {
			parts[i] = strings.TrimSpace(part)
		}
		value = strings.Join(parts, ",")
	}

	return flag.Value.Set(value)
}

// file is a settings file as read: where it is and what it sets.
type file struct {
	path   string
	values map[string]string
}

// read reads the settings file: the one --config or its variable names, which must be there, or else the one in the home folder, which need
// not be.
func (f From) read(flags *pflag.FlagSet) (file, error) {
	named := ""
	if flag := flags.Lookup(ConfigFlag); flag != nil && flag.Changed {
		named = flag.Value.String()
	} else if value, given := f.Getenv(f.EnvName(ConfigFlag)); given {
		named = value
	}

	home := f.Home
	if home == "" {
		home, _ = os.UserHomeDir()
	}

	path, must := named, named != ""
	switch {
	case strings.HasPrefix(named, "~/") && home != "":
		path = filepath.Join(home, named[2:])
	case named == "" && home != "" && f.File != "":
		path = filepath.Join(home, f.File)
	case named == "":
		return file{}, nil
	}

	opened, err := os.Open(path) //nolint:gosec // G304: the settings file the person running the tool named, or the one in their home folder
	if errors.Is(err, os.ErrNotExist) && !must {
		return file{}, nil
	}
	if err != nil {
		return file{}, fmt.Errorf("reading the settings file: %w", err)
	}
	defer func() { _ = opened.Close() }()

	read := file{path: path, values: map[string]string{}}
	lines := bufio.NewScanner(opened)
	for n := 1; lines.Scan(); n++ {
		name, value, isSetting, err := f.line(lines.Text())
		if err != nil {
			// the line is not shown: it may be the one that holds a token
			return file{}, fmt.Errorf("line %d of %s: %w", n, path, err)
		}
		if isSetting {
			read.values[name] = value
		}
	}
	if err := lines.Err(); err != nil {
		return file{}, fmt.Errorf("reading the settings file %s: %w", path, err)
	}

	return read, nil
}

// line reads one line of a settings file: NAME=value, the name spelled as the flag or as the environment spells it, with the tool's prefix or
// without, in any case. A blank line and one starting # set nothing. Quotes around a value are taken off, and nothing inside it is changed: a $
// is a $. A note after a value, a space and then a #, is no part of it, unless the value is in quotes.
func (f From) line(text string) (name, value string, isSetting bool, err error) {
	text = strings.TrimSpace(text)
	if text == "" || strings.HasPrefix(text, "#") {
		return "", "", false, nil
	}
	text = strings.TrimSpace(strings.TrimPrefix(text, "export "))

	name, value, found := strings.Cut(text, "=")
	name, value = key(strings.TrimSpace(name)), strings.TrimSpace(value)
	if !found || name == "" || strings.ContainsAny(name, " \t") {
		return "", "", false, errors.New("each line is NAME=value")
	}
	name = strings.TrimPrefix(name, key(f.Prefix)+"-")

	// a value in quotes ends at the quote that closes it, with nothing after but a note
	for _, quote := range []string{`"`, `'`} {
		if !strings.HasPrefix(value, quote) {
			continue
		}
		if end := strings.Index(value[1:], quote); end >= 0 {
			if after := strings.TrimSpace(value[end+2:]); after == "" || strings.HasPrefix(after, "#") {
				return name, value[1 : end+1], true, nil
			}
		}
	}

	for i := 1; i < len(value); i++ {
		if value[i] == '#' && (value[i-1] == ' ' || value[i-1] == '\t') {
			value = strings.TrimSpace(value[:i])

			break
		}
	}

	for _, quote := range []string{`"`, `'`} {
		if len(value) >= 2 && strings.HasPrefix(value, quote) && strings.HasSuffix(value, quote) {
			return name, value[1 : len(value)-1], true, nil
		}
	}

	return name, value, true, nil
}
