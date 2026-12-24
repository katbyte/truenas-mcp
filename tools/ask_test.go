package tools

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	mcpregistry "github.com/katbyte/go-kt/mcp/registry"
	"github.com/katbyte/go-kt/mcp/server"
	"github.com/katbyte/truenas-mcp/sdk/truenastest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// askingSession is a session of every tool the options load, to a client that answers each question it is asked with reply. asked is what it has
// been asked so far.
func askingSession(t *testing.T, nas *truenastest.NAS, opts Options, reply string) (cs *mcp.ClientSession, asked func() []string) {
	t.Helper()

	srv := mcp.NewServer(&mcp.Implementation{Name: "t", Version: "0"}, &mcp.ServerOptions{Capabilities: server.FixedTools()})
	opts.Toolsets = []string{mcpregistry.All}
	if _, err := RegisterAll(srv, connected(t, nas), opts); err != nil {
		t.Fatal(err)
	}

	st, ct := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(context.Background(), st, nil); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var questions []string
	answer := func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		mu.Lock()
		defer mu.Unlock()
		questions = append(questions, req.Params.Message)

		return &mcp.ElicitResult{Action: reply}, nil
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "0"}, &mcp.ClientOptions{ElicitationHandler: answer}).Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	return cs, func() []string {
		mu.Lock()
		defer mu.Unlock()

		return slices.Clone(questions)
	}
}

// called calls a tool and says whether it was refused.
func called(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) (refused bool) {
	t.Helper()

	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}

	return res.IsError
}

// With Ask, each call of a tool that changes runs only once the person at the client says yes to it. A call that only shows what it would
// do is not asked about: a dry run, or a delete without confirm.
func TestAsk(t *testing.T) {
	t.Parallel()

	for _, reply := range []string{"accept", "decline", "cancel"} {
		t.Run(reply, func(t *testing.T) {
			t.Parallel()

			nas := truenastest.New(t)
			storeDatasets(t, nas, "tank", "tank/media")
			snapshots := storeSnapshots(t, nas, "tank/media@first")
			cs, asked := askingSession(t, nas, Options{EnableWrite: true, EnableDelete: true, Ask: true}, reply)

			if called(t, cs, "snapshot_create", map[string]any{"dataset": "tank/media", "name": "second", "dry_run": true}) || called(t, cs, "snapshot_delete", map[string]any{"snapshot": "tank/media@first"}) {
				t.Error("a dry run or a delete without confirm was refused")
			}
			if got := asked(); len(got) != 0 {
				t.Errorf("a call that changes nothing was asked about: %q", got)
			}

			refusedCreate := called(t, cs, "snapshot_create", map[string]any{"dataset": "tank/media", "name": "second"})
			refusedDelete := called(t, cs, "snapshot_delete", map[string]any{"snapshot": "tank/media@first", "confirm": true})
			got := asked()
			if len(got) != 2 || !strings.Contains(got[0], "run snapshot_create?") || !strings.Contains(got[0], "dataset: tank/media") || !strings.Contains(got[1], "run snapshot_delete? It deletes.") || !strings.Contains(got[1], "snapshot: tank/media@first") || strings.Contains(got[1], "confirm") {
				t.Errorf("the questions = %q, want one for each call, naming the tool and what it was called with", got)
			}

			if reply == "accept" {
				if refusedCreate || refusedDelete || !snapshots.has("tank/media@second") || snapshots.has("tank/media@first") {
					t.Errorf("said yes: refused %v and %v, want one snapshot taken and the other removed", refusedCreate, refusedDelete)
				}

				return
			}
			if !refusedCreate || !refusedDelete || snapshots.has("tank/media@second") || !snapshots.has("tank/media@first") || len(nas.Calls("pool.snapshot.create"))+len(nas.Calls("pool.snapshot.delete")) != 0 {
				t.Errorf("said %s: refused %v and %v, want both refused and nothing sent", reply, refusedCreate, refusedDelete)
			}
		})
	}
}

// A client that cannot ask its user is refused a tool that asks, and Ask without EnableWrite is refused, as nothing would be there to ask about.
func TestAskNeedsAClientThatAsksAndWrites(t *testing.T) {
	t.Parallel()

	nas := truenastest.New(t)
	storeDatasets(t, nas, "tank", "tank/media")
	storeSnapshots(t, nas, "tank/media@first")
	suite := session(t, nas, Options{EnableWrite: true, Ask: true})
	if msg := suite.CallErr(t, "snapshot_create", map[string]any{"dataset": "tank/media", "name": "second"}); !strings.Contains(msg, "cannot ask its user") {
		t.Errorf("a client that cannot ask was told %q", msg)
	}
	if n := len(nas.Calls("pool.snapshot.create")); n != 0 {
		t.Errorf("%d snapshots were taken for a client that cannot ask", n)
	}

	if msg := refused(t, Options{Ask: true}); !strings.Contains(msg, "--ask needs --enable-write") {
		t.Errorf("ask without writes = %q", msg)
	}
}
