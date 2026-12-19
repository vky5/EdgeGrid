package node

import (
	"encoding/json"
	"fmt"
	"log"

	"github.com/edgegrid/edgegrid/internal/profile"
)

const identFile = "node.id"

type Identity struct {
	NodeID string `json:"node_id"`
}

// reads this node's ID from node.id, or makes and saves one the first time
// the ID is reused across restarts, and is what this node sends as node_id in its hello
//
//	// ~/.edgegrid/primary/node.id
//	{"node_id":"4be0c3a1d9f27e6b8a5c0d1e2f3a4b5c"}
//
//	node.id missing, empty or not JSON   → a new ID is made and saved over it
func LoadOrCreateIdentity(dataDir string) (*Identity, error) {
	if raw := profile.LoadToken(dataDir, identFile); raw != "" {
		var id Identity
		if json.Unmarshal([]byte(raw), &id) == nil && id.NodeID != "" {
			return &id, nil
		}
	}

	nodeID, err := profile.RandomToken(16)
	if err != nil {
		return nil, fmt.Errorf("generate node ID: %w", err)
	}
	id := &Identity{NodeID: nodeID}

	data, _ := json.Marshal(id)
	if err := profile.SaveToken(dataDir, identFile, string(data)); err != nil {
		return nil, fmt.Errorf("save node identity: %w", err)
	}
	log.Printf("[edgegrid] new node identity: %s", id.NodeID)
	return id, nil
}
