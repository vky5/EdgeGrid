package node

import (
	"context"
	"fmt"
	"log"
	"net"
	"strconv"
	"time"

	"github.com/edgegrid/edgegrid/internal/discovery"
	"tailscale.com/client/tailscale/apitype"
)

// who is on the other end of a connection, as Tailscale says, never as the peer says
//
//	From{StableID: "nPvV3wCNTRL", Name: "bravo"}
//	From{StableID: "", Name: "4be0…4b5c"}   // Tailscale didn't know them; Name falls back to the ID in their hello
type From struct {
	StableID string // Tailscale's ID for the peer; the key for ACLs and job ownership
	Name     string // for log lines and the UI only
}

// what to do with a connection that said it wants intent; it must not close conn, node does that
type Handler func(from From, conn net.Conn)

// sets what runs when a peer connects with intent, e.g. Handle(discovery.IntentBlob, files.receive)
// call it before Start; a second call for the same intent replaces the first
func (a *Node) Handle(intent discovery.IntentType, h Handler) {
	if a.handlers == nil {
		a.handlers = map[discovery.IntentType]Handler{}
	}
	a.handlers[intent] = h
}

// dials a peer and says hello with intent, so the connection is ready for that feature's own messages
// the caller closes it
func (a *Node) Open(ctx context.Context, peer discovery.Peer, intent discovery.IntentType) (net.Conn, error) {
	conn, _, err := a.open(ctx, peer, intent)
	return conn, err
}

// Open, plus the hello the peer sent back
func (a *Node) open(ctx context.Context, peer discovery.Peer, intent discovery.IntentType) (net.Conn, discovery.Hello, error) {
	dialCtx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	conn, err := a.Dial(dialCtx, "tcp", net.JoinHostPort(peer.IP.String(), strconv.Itoa(discovery.Port)))
	if err != nil {
		return nil, discovery.Hello{}, err
	}
	theirs, err := discovery.ExchangeAsDialer(conn, a.selfHello(intent), 10*time.Second)
	if err != nil {
		conn.Close()
		return nil, discovery.Hello{}, fmt.Errorf("hello: %w", err)
	}
	return conn, theirs, nil
}

// what this node says about itself when it connects, with what it wants
func (a *Node) selfHello(intent discovery.IntentType) discovery.Hello {
	return discovery.Hello{NodeID: a.NodeID(), Intent: intent}
}

// hands a connection to the handler for what the peer wants, e.g. send a file
func (a *Node) handlePeer(who *apitype.WhoIsResponse, hello discovery.Hello, conn net.Conn) {
	defer conn.Close()

	from := From{Name: hello.NodeID}
	if who != nil && who.Node != nil {
		from.StableID = string(who.Node.StableID)
		if who.Node.ComputedName != "" {
			from.Name = who.Node.ComputedName
		}
	}
	if h := a.handlers[hello.Intent]; h != nil {
		h(from, conn)
	}
	// otherwise a plain hello, or an intent this node doesn't serve
}

func (a *Node) dialAndGreet(ctx context.Context, peer discovery.Peer) error {
	conn, theirs, err := a.open(ctx, peer, discovery.IntentHello)
	if err != nil {
		return err
	}
	conn.Close()
	log.Printf("discovery: %s self-reports node_id=%s", peer.Hostname, theirs.NodeID)
	return nil
}
