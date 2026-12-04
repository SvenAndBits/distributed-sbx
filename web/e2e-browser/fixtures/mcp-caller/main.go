// mcp-caller supplies an authenticated caller, not an operator API or a guest VM.
// Seed creates the hub's database and runs before hubd opens it; call uses the
// production node tunnel.
//
//	mcp-caller seed <dir> <home>
//
// prints {"identity":{...},"hub":{"args":[...],"env":{...}}}: identity is what
// call reads first on stdin, and hub starts a hubd verb on the seeded database
// as storetest.Database.Hubd describes.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/httpapi"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/hublink"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/node"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store"
	"github.com/SvenAndBits/distributed-sbx/v2/hubd/store/storetest"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/tunnel"
)

const (
	topic     = "tpc_browser_credential_review"
	operation = "op_browser_credential_prepare"
)

type identity struct {
	Credential string `json:"credential"`
	NodeID     string `json:"nodeId"`
}

// seeded is what seed prints.
type seeded struct {
	Identity identity `json:"identity"`
	Hub      hubd     `json:"hub"`
}

// hubd is what starts a hubd verb on the seeded database.
type hubd struct {
	Args []string          `json:"args"`
	Env  map[string]string `json:"env"`
}

func main() {
	if err := run(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context) error {
	if os.Args[1] == "seed" {
		database, err := storetest.Create(os.Args[2])
		if err != nil {
			return fmt.Errorf("create caller fixture database: %w", err)
		}
		args, env := database.Hubd()
		launch := hubd{Args: args, Env: map[string]string{}}
		for _, entry := range env {
			name, value, ok := strings.Cut(entry, "=")
			if !ok {
				return fmt.Errorf("environment entry %q has no '='", entry)
			}
			launch.Env[name] = value
		}
		db, err := database.OpenContext(ctx)
		if err != nil {
			return fmt.Errorf("open caller fixture database: %w", err)
		}
		// hubd opens the database once seed exits, so a failed close fails
		// the seed.
		known, err := seed(ctx, db, os.Args[3])
		if closeErr := db.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close caller fixture database: %w", closeErr))
		}
		if err != nil {
			return err
		}
		if err := json.NewEncoder(os.Stdout).Encode(seeded{known, launch}); err != nil {
			return fmt.Errorf("write caller identity: %w", err)
		}
		return nil
	}
	var known identity
	input := json.NewDecoder(os.Stdin)
	if err := input.Decode(&known); err != nil {
		return fmt.Errorf("read caller identity: %w", err)
	}
	machine, err := node.New(node.Config{
		ID: known.NodeID, Cols: 80, Rows: 24,
	})
	if err != nil {
		return fmt.Errorf("create caller node: %w", err)
	}
	// Close owns its cleanup deadlines and must drain after the call context ends.
	defer machine.Close() //nolint:contextcheck,errcheck // this caller opens no terminals
	machine.UseLifecycleCustody(&node.AcceptanceStore{Dir: filepath.Join(os.Args[3], "custody")}, nil)
	const token = "browser-caller-private-node-api"
	api := httptest.NewServer((&httpapi.Server{
		Node: machine, Token: token,
	}).Handler())
	defer api.Close()
	ws, _, err := websocket.Dial(ctx, strings.Replace(os.Args[2], "http:", "ws:", 1)+"/enroll", &websocket.DialOptions{ //nolint:bodyclose // successful WebSocket upgrade has no response body
		HTTPHeader: http.Header{"Authorization": {"Bearer " + known.Credential}},
	})
	if err != nil {
		return fmt.Errorf("connect caller tunnel: %w", err)
	}
	defer ws.CloseNow() //nolint:errcheck // caller process owns the connection
	if err := wsjson.Write(ctx, ws, protocol.EnrollRequest{Name: "Browser MCP caller", InstanceID: machine.InstanceID(), Token: token}); err != nil {
		return fmt.Errorf("describe caller: %w", err)
	}
	if _, _, err := ws.Read(ctx); err != nil {
		return fmt.Errorf("read caller enrollment: %w", err)
	}
	uplink := &tunnel.Uplink{}
	go func() {
		if err := tunnel.Serve(ctx, ws, strings.TrimPrefix(api.URL, "http://"), nil, uplink); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
	}()
	if err := uplink.WaitConnected(ctx); err != nil {
		return fmt.Errorf("wait for caller tunnel: %w", err)
	}
	var call struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := input.Decode(&call); err != nil {
		return fmt.Errorf("read caller tool request: %w", err)
	}
	answer, err := hublink.NewControl(uplink).MCP(ctx, topic, call.Name, call.Arguments)
	if err != nil {
		return fmt.Errorf("call hub MCP tool: %w", err)
	}
	if _, err := fmt.Fprintln(os.Stdout, string(answer)); err != nil {
		return fmt.Errorf("write caller tool result: %w", err)
	}
	return nil
}

// seed enrolls the caller and creates its topic with MCP enabled in db, and
// returns the caller's identity.
func seed(ctx context.Context, db *store.Store, home string) (identity, error) {
	grant, err := db.CreateEnrollmentToken(ctx, store.TokenGrant{})
	if err != nil {
		return identity{}, fmt.Errorf("create caller enrollment: %w", err)
	}
	enrolled, err := db.Enroll(ctx, grant.Token, protocol.EnrollRequest{Name: "Browser MCP caller"})
	if err != nil {
		return identity{}, fmt.Errorf("enroll caller identity: %w", err)
	}
	snap, err := db.CreateTopicLifecycle(ctx, store.Topic{ID: topic, NodeID: enrolled.Node.ID, Name: "Credential review"}, operation, store.ExecutionProfile{})
	if err != nil {
		return identity{}, fmt.Errorf("create caller topic: %w", err)
	}
	// No VM is needed for approval/authentication. Retain an interrupted
	// prepare so the real node inventory settles it as process_lost rather
	// than pretending this caller has a ready sandbox or omitting lifecycle.
	custody := &node.AcceptanceStore{Dir: filepath.Join(home, "custody")}
	if err := custody.Accept(topic, node.Acceptance{
		OperationID: operation, Kind: string(protocol.OperationPrepare),
		Generation: snap.Generation, Revision: snap.Revision,
		Daemon: "browser-caller-before-restart", AcceptedAt: time.Now().UTC(),
	}); err != nil {
		return identity{}, fmt.Errorf("record caller preparation custody: %w", err)
	}
	if err := db.SetTopicMCPEnabled(ctx, topic, true); err != nil {
		return identity{}, fmt.Errorf("enable caller MCP: %w", err)
	}
	return identity{enrolled.Credential, enrolled.Node.ID}, nil
}
