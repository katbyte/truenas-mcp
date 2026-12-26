package settings

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/spf13/pflag"
)

// The two flags a tool whose server may be plain http shares with every other.
const (
	AllowHTTPFlag    = "allow-http"
	AllowHTTPForFlag = "allow-http-for"
)

// PlainHTTP is how far a tool may talk to its server over plain http, which sends what signs it in where anything on the network can read it: not
// at all, to the servers named, or to any. One on this machine needs neither. The tool hands both to the client it talks with, which keeps the rule.
type PlainHTTP struct {
	// Server is what the tool talks to and Secret what plain http would give away, as the help says them: "Sonarr", "the API key"
	Server, Secret string

	// Allow lets it talk to any server over plain http, --allow-http
	Allow bool
	// For lets it talk to the servers at these addresses alone, --allow-http-for: each a url, or a host and port
	For []string
}

// PlainHTTPFlags adds --allow-http and --allow-http-for, for a tool whose server may be plain http: one whose server never is does not call it,
// and has neither. They fill p once the command line is read and Load has run. Set its Server and Secret first: the help names them.
func PlainHTTPFlags(flags *pflag.FlagSet, p *PlainHTTP) {
	flags.BoolVar(&p.Allow, AllowHTTPFlag, false, fmt.Sprintf("talk to %s over plain http, which sends %s where anything on the network can read it; one on this machine needs no flag", p.Server, p.Secret))
	flags.StringSliceVar(&p.For, AllowHTTPForFlag, nil, fmt.Sprintf("talk to %s over plain http at these addresses alone, each a url or host:port, and refuse it anywhere else: the narrower --allow-http", p.Server))
}

// Check refuses a choice that contradicts itself, in the words of the flags and of the tool's environment: both given, where the list narrows
// nothing, or a listed address that is https already. A tool calls it before it connects to anything.
func (p PlainHTTP) Check(from From) error {
	if p.Allow && len(p.For) > 0 {
		return fmt.Errorf("--allow-http (%s) allows plain http to every server, so --allow-http-for (%s) beside it narrows nothing: give one of them", from.EnvName(AllowHTTPFlag), from.EnvName(AllowHTTPForFlag))
	}

	for _, address := range p.For {
		if at := strings.ToLower(strings.TrimSpace(address)); strings.HasPrefix(at, "https://") || strings.HasPrefix(at, "wss://") {
			return fmt.Errorf("--allow-http-for (%s) lists an address that is not plain http: it names the servers plain http is allowed for, and a secure one needs no naming", from.EnvName(AllowHTTPForFlag))
		}
	}

	return nil
}

// Hint is what a refusal of a plain http server goes on to say: how to allow the one at address, or any. A tool adds it to its client's refusal,
// so each says it in the same words. The address is the server's as it was given, and only its host and port are repeated.
func (PlainHTTP) Hint(from From, address string) string {
	return fmt.Sprintf("--allow-http-for %s (%s) allows this server alone, or --allow-http (%s=true) any", place(address), from.EnvName(AllowHTTPForFlag), from.EnvName(AllowHTTPFlag))
}

// errNoPlace is an address with no host and port to repeat.
var errNoPlace = errors.New("no host in the address")

// place is the host and port of a server's address, to be typed after --allow-http-for, or words for one when the address has none to show.
func place(address string) string {
	at, err := hostAndPort(strings.TrimSpace(address))
	if err != nil {
		return "with its address"
	}

	return at
}

// hostAndPort takes the host and port out of a url, or answers a bare host and port as it is: never a name and password written before them.
func hostAndPort(address string) (string, error) {
	if !strings.Contains(address, "://") {
		address = "http://" + address
	}

	u, err := url.Parse(address)
	if err != nil || u.Host == "" {
		return "", errNoPlace
	}

	return u.Host, nil
}
