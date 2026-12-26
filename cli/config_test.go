package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/katbyte/go-kt/mcp/registry"
	"github.com/spf13/cobra"
)

const (
	testServer = "nas.example.net"
	testUser   = "metrics"
	testKey    = "1-aKeyOfSomeLength"
	fromHome   = "from-home"
	fromEnv    = "from-env"
	noInfo     = "*_info"
	nasPEM     = "/etc/nas.pem"
	allSets    = "all"
	// on is how a boolean is switched on from the environment or a file
	on = "true"
)

// load reads a command line as the binary does and fills the rest of the settings from the environment given and the settings file in home.
// Reading the settings is go-kt's and tested there; what is tested here is that every setting of this tool is read that way.
func load(t *testing.T, home string, env map[string]string, args ...string) (*FlagData, error) {
	t.Helper()

	root := &cobra.Command{Use: toolName}
	f := configureFlags(root)
	f.from.Home = home
	f.from.Getenv = func(name string) (string, bool) {
		value, set := env[name]

		return value, set
	}
	if err := root.ParseFlags(args); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	err := f.load(root)

	return f, err
}

func write(t *testing.T, dir, name, body string) string {
	t.Helper()

	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

// A flag beats the environment, and the environment the settings file, so a container can override what is baked into an image.
func TestSettingsComeFromFlagsTheEnvironmentAndTheHomeFile(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	write(t, home, ".truenas-mcp", "SERVER="+fromHome+"\nTOKEN="+fromHome+"\nCERTIFICATE_FILE="+nasPEM+"\nTRUENAS_ENABLE_WRITE=true\nDENY_TOOLS="+noInfo+"\nLISTEN=:1\n")

	f, err := load(t, home, map[string]string{"TRUENAS_SERVER": fromEnv, "TRUENAS_USERNAME": fromEnv}, "--username", testUser)
	if err != nil {
		t.Fatal(err)
	}
	if f.Username != testUser || f.Server != fromEnv || f.Token != fromHome || f.CertificateFile != nasPEM {
		t.Errorf("user %q, server %q, token from the file %t, certificate %q: want the flag, the environment, and the file for the rest", f.Username, f.Server, f.Token == fromHome, f.CertificateFile)
	}
	if !f.Tools.EnableWrite || !slices.Equal(f.Tools.Deny, []string{noInfo}) || f.Serve.Listen != ":1" || f.Serve.Name != toolName || f.Serve.EnvPrefix != envPrefix {
		t.Errorf("the settings every server shares: %+v, %+v", f.Tools, f.Serve)
	}

	// with nothing anywhere, nothing is set: the tool only reads, over stdio
	if f, err := load(t, t.TempDir(), nil); err != nil || f.Server != "" || f.Token != "" || f.Tools.EnableWrite || f.Serve.Listen != "" {
		t.Errorf("with nothing given = %+v, %v", f, err)
	}
}

// Every documented TRUENAS_* variable has to reach its setting: one that does not is invisible until someone sets it and nothing happens.
func TestEveryEnvironmentVariableReachesItsSetting(t *testing.T) {
	t.Parallel()

	for _, env := range []struct {
		key, value string
		check      func(*FlagData) bool
	}{
		{"TRUENAS_SERVER", testServer, func(f *FlagData) bool { return f.Server == testServer }},
		{"TRUENAS_USERNAME", testUser, func(f *FlagData) bool { return f.Username == testUser }},
		{"TRUENAS_TOKEN", "tok", func(f *FlagData) bool { return f.Token == "tok" }},
		{"TRUENAS_CERTIFICATE_FILE", nasPEM, func(f *FlagData) bool { return f.CertificateFile == nasPEM }},
		{"TRUENAS_CA_FILE", "/etc/ca.pem", func(f *FlagData) bool { return f.CAFile == "/etc/ca.pem" }},
		{"TRUENAS_SKIP_CERTIFICATE_CHECK", on, func(f *FlagData) bool { return f.SkipCertificateCheck }},
		{"TRUENAS_TOKEN_FILE", "/etc/nas.key", func(f *FlagData) bool { return f.TokenFile == "/etc/nas.key" }},
		{"TRUENAS_SEND_KEY_UNCHECKED", on, func(f *FlagData) bool { return f.SendKeyUnchecked }},
		{"TRUENAS_NO_CHANNEL_BINDING", on, func(f *FlagData) bool { return f.NoChannelBinding }},
		{"TRUENAS_ENABLE_WRITE", on, func(f *FlagData) bool { return f.Tools.EnableWrite }},
		{"TRUENAS_ENABLE_DELETE", on, func(f *FlagData) bool { return f.Tools.EnableDelete }},
		{"TRUENAS_ASK", on, func(f *FlagData) bool { return f.Tools.Ask }},
		{"TRUENAS_TOOLSETS", "core,all", func(f *FlagData) bool { return slices.Equal(f.Tools.Toolsets, []string{"core", allSets}) }},
		{"TRUENAS_ALLOW_TOOLS", "server_*", func(f *FlagData) bool { return slices.Equal(f.Tools.Allow, []string{"server_*"}) }},
		{"TRUENAS_DENY_TOOLS", noInfo, func(f *FlagData) bool { return slices.Equal(f.Tools.Deny, []string{noInfo}) }},
		{"TRUENAS_LISTEN", ":8080", func(f *FlagData) bool { return f.Serve.Listen == ":8080" }},
		{"TRUENAS_AUTH_TOKEN", "bearer", func(f *FlagData) bool { return f.Serve.AuthToken == "bearer" }},
		{"TRUENAS_ALLOW_NO_AUTH", on, func(f *FlagData) bool { return f.Serve.AllowNoAuth }},
	} {
		if f, err := load(t, t.TempDir(), map[string]string{env.key: env.value}); err != nil || !env.check(f) {
			t.Errorf("%s=%s did not reach its setting: %v", env.key, env.value, err)
		}
	}
}

// --config names a settings file to read in place of the one in home, and a name in either that is no setting stops the start. --read-only was a
// setting once: a file that still holds it is told so, and not quietly left to do nothing.
func TestTheSettingsFile(t *testing.T) {
	t.Parallel()

	home, elsewhere := t.TempDir(), t.TempDir()
	write(t, home, ".truenas-mcp", "SERVER="+fromHome+"\nTOKEN="+fromHome+"\n")
	named := write(t, elsewhere, "work", "SERVER=from-named\n")

	for name, how := range map[string]struct {
		env  map[string]string
		args []string
	}{
		"the flag":     {nil, []string{"--config", named}},
		"the variable": {map[string]string{"TRUENAS_CONFIG": named}, nil},
	} {
		if f, err := load(t, home, how.env, how.args...); err != nil || f.Server != "from-named" || f.Token != "" {
			t.Errorf("a file named by %s: server %q, token set %t, %v; want the named file alone", name, f.Server, f.Token != "", err)
		}
	}

	for name, body := range map[string]string{"READ_ONLY": "SERVER=" + testServer + "\nREAD_ONLY=true\n", "ENABLE_WRITES": "ENABLE_WRITES=true\nTOKEN=" + testKey + "\n"} {
		wrong := t.TempDir()
		path := write(t, wrong, ".truenas-mcp", body)
		if _, err := load(t, wrong, nil); err == nil || !strings.Contains(err.Error(), name+" in "+path+" names no setting") || strings.Contains(err.Error(), testKey) {
			t.Errorf("a file holding %s: %v, want the start stopped naming it and the file", name, err)
		}
	}

	// a line that cannot be read is said to be wrong without being repeated: it may be the one holding a key
	bad := t.TempDir()
	path := write(t, bad, ".truenas-mcp", "SERVER="+testServer+"\n"+testKey+"\n")
	if _, err := load(t, bad, nil); err == nil || !strings.Contains(err.Error(), "line 2 of "+path) || !strings.Contains(err.Error(), "each line is NAME=value") || strings.Contains(err.Error(), testKey) {
		t.Errorf("a line that cannot be read: %v", err)
	}
}

// A session only reads unless it is told otherwise, and with no toolset asked for gets the default set; an allow list alone is the whole choice.
// Deletes and asking are changes: each is refused with writes off, naming this tool's variable.
func TestToolOptionsReadUntilToldOtherwise(t *testing.T) {
	t.Parallel()

	opts, err := (&FlagData{}).ToolOptions()
	if err != nil || opts.EnableWrite || opts.EnableDelete || !slices.Equal(opts.Toolsets, DefaultToolsets) {
		t.Errorf("with nothing said the options are %+v (%v)", opts, err)
	}
	if opts, _ = (&FlagData{Tools: registry.Selection{Allow: []string{"server_info"}}}).ToolOptions(); len(opts.Toolsets) != 0 {
		t.Errorf("an allow list alone also asked for the toolsets %v", opts.Toolsets)
	}
	if opts, _ = (&FlagData{Tools: registry.Selection{EnableWrite: true, EnableDelete: true, Toolsets: []string{allSets}}}).ToolOptions(); !opts.EnableWrite || !opts.EnableDelete || opts.Toolsets[0] != allSets {
		t.Errorf("writes, deletes and every toolset were asked for, and the options are %+v", opts)
	}

	for alone, sel := range map[string]registry.Selection{flagDelete: {EnableDelete: true}, "--ask": {Ask: true}} {
		if _, err := (&FlagData{Tools: sel}).ToolOptions(); err == nil || !strings.Contains(err.Error(), alone+" needs --enable-write (TRUENAS_ENABLE_WRITE=true)") {
			t.Errorf("%s with writes off = %v", alone, err)
		}
	}
}

// NewConn is where a missing address or API key is caught, and an address that would get the key revoked, before anything tries to talk to the NAS.
func TestAConnectionThatCannotWorkIsRefusedBeforeAnythingIsDialled(t *testing.T) {
	t.Parallel()

	if _, err := (&FlagData{}).NewConn(); err == nil {
		t.Error("a connection with no server should be refused")
	}
	if _, err := (&FlagData{Server: testServer}).NewConn(); err == nil {
		t.Error("a connection with no API key should be refused")
	}
	if _, err := (&FlagData{Server: "http://" + testServer, Token: testKey}).NewConn(); err == nil {
		t.Error("an address with no TLS should be refused: TrueNAS revokes a key sent over one")
	}
	if _, err := (&FlagData{Server: testServer, Token: testKey, CAFile: "no-such-file.pem"}).NewConn(); err == nil {
		t.Error("a certificate authority file that is not there should be refused")
	}

	for _, f := range []*FlagData{
		{Server: testServer, Token: testKey},
		{Server: testServer, Username: testUser, Token: testKey},
		{Server: "https://" + testServer + ":8443", Username: testUser, Token: testKey, SkipCertificateCheck: true},
	} {
		conn, err := f.NewConn()
		if err != nil {
			t.Errorf("a complete configuration was refused: %v", err)

			continue
		}
		_ = conn.Close()
	}
}
