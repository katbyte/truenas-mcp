package cli

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/katbyte/go-kt/clog"
	"github.com/katbyte/go-kt/mcp/registry"
	"github.com/katbyte/go-kt/mcp/server"
	"github.com/katbyte/go-kt/settings"
	"github.com/katbyte/go-kt/version"
	"github.com/katbyte/truenas-mcp/sdk/truenasrpc"
	"github.com/katbyte/truenas-mcp/tools"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const (
	toolName = "truenas-mcp"
	// envPrefix starts every environment variable the tool reads: TRUENAS_SERVER for --server
	envPrefix = "TRUENAS"
)

// FlagData is every setting the tool takes. The command line fills what was typed, and load the rest from the environment and the settings file.
type FlagData struct {
	Server               string
	Username             string
	Token                string
	CertificateFile      string
	CAFile               string
	SkipCertificateCheck bool
	TokenFile            string
	SendKeyUnchecked     bool
	NoChannelBinding     bool

	// Tools is which tools a session gets and Serve is how the server is reached: the settings every server shares, declared by go-kt
	Tools registry.Selection
	Serve server.Options

	// flags holds every setting, and from says where one not typed comes from
	flags *pflag.FlagSet
	from  settings.From
}

func configureFlags(root *cobra.Command) *FlagData {
	pflags := root.PersistentFlags()
	f := &FlagData{Serve: server.Options{Name: toolName, EnvPrefix: envPrefix}, flags: pflags, from: settings.From{Prefix: envPrefix, File: "." + toolName}}

	pflags.StringVarP(&f.Server, "server", "s", "", "the TrueNAS's address, e.g. nas.example.net or https://nas.example.net:8443, or unix:// when run on the NAS itself, which needs no key")
	pflags.StringVarP(&f.Username, "username", "u", "", "the user the API key was made for (without it the key is logged in the older way, by being sent)")
	pflags.StringVarP(&f.Token, "token", "t", "", "the TrueNAS API key (consider exporting to TRUENAS_TOKEN instead)")
	pflags.StringVar(&f.CertificateFile, "certificate-file", "", "the TrueNAS's own certificate as a PEM file, accepted whatever name is on it: for a NAS still on the certificate it came with")
	pflags.StringVar(&f.CAFile, "ca-file", "", "a PEM file of the certificate authority that signed the TrueNAS's certificate, for a NAS given one made out to its name")
	pflags.BoolVar(&f.SkipCertificateCheck, "skip-certificate-check", false, "take whatever certificate the TrueNAS shows: nothing then says it is the NAS that answers, and a TrueNAS before version 26 is not sent the key unless --send-key-unchecked says so")
	pflags.StringVar(&f.TokenFile, "token-file", "", "a file holding the TrueNAS API key, or a key file as TrueNAS hands one out, in place of --token")
	pflags.BoolVar(&f.SendKeyUnchecked, "send-key-unchecked", false, "with --skip-certificate-check, send the key to a TrueNAS before version 26 all the same: it takes a key only as it is, so whatever answers at the address is handed it")
	pflags.BoolVar(&f.NoChannelBinding, "no-channel-binding", false, "do not tie the login to the certificate the TrueNAS shows: for a TrueNAS 26 or later reached through a reverse proxy, which shows a certificate of its own")

	registry.Flags(pflags, &f.Tools, "groups of tools to register: all, "+strings.Join(tools.ToolsetOrder, ", ")+" (core and audit by default; core is always included), or a resource family like pool")
	server.Flags(pflags, &f.Serve)
	settings.Flags(pflags, f.from)

	return f
}

// load fills every setting not typed on the command line from the environment, or else from the settings file. A command that reads a setting calls
// it first; one that reads none, as version, still runs beside a settings file that is wrong. A setting that is wrong is said alone, with no list of
// every flag after it.
func (f *FlagData) load(cmd *cobra.Command) error {
	if err := settings.Load(f.flags, f.from); err != nil {
		cmd.SilenceUsage = true

		return err
	}

	return nil
}

// NewConn is a connection to the configured TrueNAS, which says what it does in the process's log at the level TRUENAS_LOG sets, with the key hidden.
// Nothing is dialled until it is first called on.
func (f *FlagData) NewConn() (*truenasrpc.Conn, error) {
	key := f.Token
	if f.TokenFile != "" {
		if key != "" {
			return nil, errors.New("the TrueNAS API key is given twice, as token and as token-file: give one")
		}

		text, err := os.ReadFile(f.TokenFile)
		if err != nil {
			return nil, fmt.Errorf("reading the TrueNAS API key file: %w", err)
		}
		key = string(text)
	}

	var how []truenasrpc.LoginOption
	if f.SendKeyUnchecked {
		how = append(how, truenasrpc.EvenUnchecked())
	}
	if f.NoChannelBinding {
		how = append(how, truenasrpc.WithoutChannelBinding())
	}

	cred := truenasrpc.APIKey(f.Username, key, how...)
	switch {
	case key == "" && truenasrpc.OverSocket(f.Server):
		// on the NAS itself, over its own socket, the NAS can see who is asking
		cred = truenasrpc.LocalUser()
	case f.Username == "":
		cred = truenasrpc.APIKeyOnly(key, how...)
	}

	opts := []truenasrpc.Option{truenasrpc.WithLog(clog.Log), truenasrpc.WithUserAgent("truenas-mcp/" + version.Version)}
	if f.CertificateFile != "" {
		opts = append(opts, truenasrpc.WithCertificateFile(f.CertificateFile))
	}
	if f.CAFile != "" {
		opts = append(opts, truenasrpc.WithCAFile(f.CAFile))
	}
	if f.SkipCertificateCheck {
		opts = append(opts, truenasrpc.WithoutCertificateCheck())
	}

	return truenasrpc.New(f.Server, cred, opts...)
}

// hinted is a connection's error with the flags that answer it added, where there are any: the connection says what to do in its own words, and a
// person at a command line needs the names of the flags.
func hinted(err error) error {
	login, refused := errors.AsType[*truenasrpc.LoginError](err)
	_, otherName := errors.AsType[x509.HostnameError](err)
	_, untrusted := errors.AsType[*tls.CertificateVerificationError](err)

	switch {
	case errors.Is(err, truenasrpc.ErrNothingVouches):
		return fmt.Errorf("%w (--certificate-file hands over the certificate, --send-key-unchecked sends the key anyway)", err)
	case refused && login.Tied:
		return fmt.Errorf("%w (--no-channel-binding leaves the login untied)", err)
	case otherName:
		return fmt.Errorf("%w (--certificate-file)", err)
	case untrusted:
		return fmt.Errorf("%w (--certificate-file, --ca-file or --skip-certificate-check)", err)
	default:
		return err
	}
}

// DefaultToolsets is what the binary registers when neither --toolsets nor --allow-tools is given: enough to know which NAS this is and what it holds,
// and the audits that find what is wrong with it, which is what the server is for; nothing that writes. Every tool's definition is spent from a
// client's context before a question is asked, so the rest is asked for with --toolsets, or --toolsets all for everything.
var DefaultToolsets = []string{"core", "audit"}

// ToolOptions maps the flags onto the tool registration options. An allow list with no --toolsets is the whole choice: it already says which tools to
// load, so the default set is not added to it. Beside --toolsets it adds its tools to the sets. A session only reads unless --enable-write says
// otherwise.
func (f *FlagData) ToolOptions() (tools.Options, error) {
	if err := f.Tools.Check(envPrefix); err != nil {
		return tools.Options{}, err
	}
	sel := f.Tools.WithDefaultSets(DefaultToolsets...)

	return tools.Options{
		EnableWrite:  sel.EnableWrite,
		EnableDelete: sel.EnableDelete,
		Ask:          sel.Ask,
		Toolsets:     sel.Toolsets,
		Allow:        sel.Allow,
		Deny:         sel.Deny,
	}, nil
}
