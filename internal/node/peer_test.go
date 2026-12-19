package node

import (
	"net"
	"testing"

	"github.com/edgegrid/edgegrid/internal/discovery"
	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/tailcfg"
)

// who counts is who Tailscale says, not who the hello claims
//
//	WhoIs says nPvV3wCNTRL "bravo", hello says "claimed-id"   → From{StableID: "nPvV3wCNTRL", Name: "bravo"}
//	WhoIs knows nothing, hello says "4be0…4b5c"               → From{StableID: "", Name: "4be0…4b5c"}
func TestHandlePeerTakesWhoFromTailscale(t *testing.T) {
	bravo := &apitype.WhoIsResponse{Node: &tailcfg.Node{StableID: "nPvV3wCNTRL", ComputedName: "bravo"}}
	cases := []struct {
		name string
		who  *apitype.WhoIsResponse
		want From
	}{
		{"tailscale knows them", bravo, From{StableID: "nPvV3wCNTRL", Name: "bravo"}},
		{"tailscale doesn't", nil, From{Name: "claimed-id"}},
	}
	for _, c := range cases {
		n := Local(t.TempDir(), nil)
		var got From
		n.Handle(discovery.IntentBlob, func(from From, conn net.Conn) { got = from })
		a, b := net.Pipe()
		n.handlePeer(c.who, discovery.Hello{NodeID: "claimed-id", Intent: discovery.IntentBlob}, a)
		b.Close()
		if got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

// an intent nobody registered is closed without a word, e.g. a plain hello or a newer feature
func TestHandlePeerClosesAnUnknownIntent(t *testing.T) {
	n := Local(t.TempDir(), nil)
	a, b := net.Pipe()
	n.handlePeer(nil, discovery.Hello{Intent: discovery.IntentJob}, a)
	if _, err := b.Read(make([]byte, 1)); err == nil {
		t.Error("connection still open after an intent with no handler")
	}
}
