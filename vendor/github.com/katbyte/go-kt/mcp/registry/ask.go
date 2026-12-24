package registry

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/katbyte/go-kt/outside"
)

const (
	// askedAs names the question in a call's answer, and the person's reply when the call comes back
	askedAs = "confirm"
	// askedArguments is the most of a call's arguments a person is shown, and askedArgument the most of any one of them
	askedArguments = 1000
	askedArgument  = 200
	// hidden stands in a question for a value that is not shown: plainer for a person than the write line's word
	hidden = "(hidden)"
)

// asking puts a call of some tools to the person at the client before it runs (Selection.Ask). On the protocol from 2026-07-28 the call is answered
// with the question, and the client asks its user and sends the call again with the reply. An older client knows nothing of a question in an
// answer, so it is sent the question as a request of the server's own and the call waits for the reply. Over HTTP the server keeps no session, so
// there it has no way to send one and an older client is refused.
type asking struct {
	tools map[string]bool
	// server is the name the server gives itself, which the question leads with: a person with several servers has to know which one asks
	server string
	// key signs what was asked about, so a yes to one call cannot be sent back with another's arguments
	key []byte
}

func newAsking(tools map[string]bool, server string) *asking {
	a := &asking{tools: tools, server: outside.Text(server, 100), key: make([]byte, 32)}
	_, _ = rand.Read(a.key) // which never fails: it fills the key or stops the program

	return a
}

// about reports whether a tool's calls are asked about.
func (a *asking) about(name string) bool { return a != nil && a.tools[name] }

// put is nil when the person said yes to this very call, which then goes on. Otherwise it is what the call is answered with: the question, for a
// call on the newest protocol not asked about yet, or a refusal, with how the write line says the call ended: the person did not say yes, or the
// client has no way to ask.
func (a *asking) put(ctx context.Context, p pending, session *mcp.ServerSession, call *mcp.CallToolParamsRaw, risk, shown string) (answer *mcp.CallToolResult, outcome string) {
	// only a call on the newest protocol says which it speaks, and only such a client reads a question in an answer
	_, inAnswers := call.Meta[mcp.MetaKeyProtocolVersion]
	switch {
	case !inAnswers && unheard(session):
		return failed(errNoSession), outcomeRefused
	case !canAsk(session):
		return failed(errCannotAsk), outcomeRefused
	}

	asked := question(a.server, p, risk, shown)
	if !inAnswers {
		reply, err := session.Elicit(ctx, asked)
		if err != nil || reply == nil {
			return failed(fmt.Errorf("the person at the client could not be asked, so %s was not run: %w", p.name, cmp.Or(err, errNoReply))), outcomeRefused
		}

		return a.replied(p, reply)
	}

	signed := a.sign(p.name, call.Arguments)
	reply, replied := call.InputResponses[askedAs].(*mcp.ElicitResult)
	if !replied || reply == nil || !hmac.Equal([]byte(signed), []byte(call.RequestState)) {
		return &mcp.CallToolResult{InputRequests: mcp.InputRequestMap{askedAs: asked}, RequestState: signed}, ""
	}

	return a.replied(p, reply)
}

// replied is nil for a yes, and otherwise the refusal a call is answered with when the person did not say it.
func (*asking) replied(p pending, reply *mcp.ElicitResult) (answer *mcp.CallToolResult, outcome string) {
	if reply.Action == "accept" {
		return nil, ""
	}

	return failed(fmt.Errorf("the person at the client was asked and did not say yes, so %s was not run: do not call it again unless they ask for it", p.name)), outcomeDeclined
}

// errNoReply is a client that answered a question with nothing.
var errNoReply = errors.New("the client gave no reply")

// failed is a call answered with what went wrong.
func failed(err error) *mcp.CallToolResult {
	answer := &mcp.CallToolResult{}
	answer.SetError(err)

	return answer
}

// sign is what ties a reply to the call it was a reply to: the tool and its arguments, under this server's key.
func (a *asking) sign(name string, arguments []byte) string {
	mac := hmac.New(sha256.New, a.key)
	mac.Write([]byte(name))
	mac.Write([]byte{0})
	mac.Write(arguments)

	return hex.EncodeToString(mac.Sum(nil))
}

// question is what the person is asked: which server asks, the tool and what is at stake on the first line, what it was called with, then the
// first sentence of what the tool says it does. A client may show only the first few lines, so what matters most comes first and no line is left
// blank. There is nothing to fill in, only yes or no.
func question(server string, p pending, risk, shown string) *mcp.ElicitParams {
	asked := "Run " + p.name + "?"
	if server != "" {
		asked = server + ": run " + p.name + "?"
	}
	if risk != "" {
		asked += " " + risk
	}

	if shown != "" {
		asked += "\n" + shown
	}
	if does := firstSentence(p.description); does != "" {
		asked += "\n" + does
	}

	return &mcp.ElicitParams{Message: asked, RequestedSchema: &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{}}}
}

// firstSentence is a description up to its first full stop, colon or line break, which is enough to say what a tool is to someone who knows only
// its name. One still too long is cut at a whole word.
func firstSentence(description string) string {
	description = strings.TrimSpace(description)
	for _, end := range []string{"\n", ". ", ": "} {
		if cut := strings.Index(description, end); cut >= 0 {
			description = description[:cut]
		}
	}
	description = strings.TrimRight(outside.Text(description, 0), ".: ")

	if words := []rune(description); len(words) > askedArgument {
		description = string(words[:askedArgument])
		if cut := strings.LastIndex(description, " "); cut > 0 {
			description = description[:cut]
		}

		return strings.TrimRight(description, ",;: ") + "…"
	}
	if description == "" {
		return ""
	}

	return description + "."
}

// calledWith is a call's arguments, already blanked, one to a line by name: easier on a person than a line of JSON. They come in the order the
// tool takes them, which puts what is acted on before the switches, then any others by name; the one named leaveOut is left out. A map gives a
// line for each thing in it. What does not read as named arguments is shown as it came.
func calledWith(arguments string, order []string, leaveOut string) string {
	dec := json.NewDecoder(strings.NewReader(arguments))
	dec.UseNumber()
	var named map[string]any
	if err := dec.Decode(&named); err != nil {
		return outside.Text(strings.ReplaceAll(arguments, blanked, hidden), askedArguments)
	}

	names := make([]string, 0, len(named))
	for _, name := range order {
		if _, sent := named[name]; sent {
			names = append(names, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(named)) {
		if !slices.Contains(order, name) {
			names = append(names, name)
		}
	}

	var lines []string
	length := 0
	for _, name := range names {
		if name == leaveOut {
			continue
		}

		for _, line := range held(name, named[name]) {
			line = outside.Text(line, askedArgument)
			if length += len(line); length > askedArguments {
				return strings.Join(append(lines, "…"), "\n")
			}
			lines = append(lines, line)
		}
	}

	return strings.Join(lines, "\n")
}

// held is one argument as lines of a question: a map is a line for each thing in it, named by the way to it, and anything else is one line.
func held(name string, value any) []string {
	switch value := value.(type) {
	case map[string]any:
		if len(value) == 0 {
			return []string{name + ": {}"}
		}

		var lines []string
		for _, inner := range slices.Sorted(maps.Keys(value)) {
			lines = append(lines, held(name+"."+inner, value[inner])...)
		}

		return lines
	case string:
		return []string{name + ": " + strings.ReplaceAll(value, blanked, hidden)}
	default:
		var text strings.Builder
		enc := json.NewEncoder(&text)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(value); err != nil {
			return []string{name + ": " + hidden}
		}

		return []string{name + ": " + strings.ReplaceAll(strings.TrimSuffix(text.String(), "\n"), blanked, hidden)}
	}
}

// errCannotAsk is why a call that must be asked about was not run for a client with no way to ask its user.
var errCannotAsk = errors.New("this server asks the person at the client before it runs a tool that changes or deletes, and this client cannot ask its user, so the tool was not run: it needs a client that can ask, or a server started without asking")

// errNoSession is why such a call was not run for an older client of a server that keeps no session: whether or not the client can ask, the server
// cannot reach it with a question.
var errNoSession = errors.New("this server asks the person at the client before it runs a tool that changes or deletes, and over HTTP it can ask only a client on the protocol from 2026-07-28 or newer, so the tool was not run: it needs such a client, the server run over stdio, or a server started without asking")

// unheard reports whether nothing a client said at the start was kept, as over HTTP, where the SDK stands in an opening with neither the client's
// name nor what it can do.
func unheard(session *mcp.ServerSession) bool {
	if session == nil {
		return false
	}
	said := session.InitializeParams()

	return said != nil && said.Capabilities == nil && said.ClientInfo == nil
}

// canAsk reports whether a client said it can put a question to its user.
func canAsk(session *mcp.ServerSession) bool {
	if session == nil {
		return false
	}
	said := session.InitializeParams()

	return said != nil && said.Capabilities != nil && said.Capabilities.Elicitation != nil
}
