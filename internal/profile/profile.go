// Package profile is everything about one EdgeGrid profile on this machine, before any node runs:
// which data folder it uses (~/.edgegrid/<name>), its settings, its lock, its log and the small values saved in it.
package profile

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

type appConfig struct {
	Active string `json:"active"`
}

// the folder that holds every profile, ~/.edgegrid, made if missing
func Root() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	root := filepath.Join(home, ".edgegrid")
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", fmt.Errorf("create %s: %w", root, err)
	}
	return root, nil
}

func appJSONPath(root string) string { return filepath.Join(root, "app.json") }

// the active profile's name, e.g. "primary", or "" if none is set
func Active() string {
	root, err := Root()
	if err != nil {
		return ""
	}
	data, err := os.ReadFile(appJSONPath(root))
	if err != nil {
		return ""
	}
	var cfg appConfig
	if json.Unmarshal(data, &cfg) != nil {
		return ""
	}
	return cfg.Active
}

// the active profile's data folder, e.g. ~/.edgegrid/primary, or "" if none is active
// callers then use their own default, ./data
func Dir() string {
	name := Active()
	if name == "" {
		return ""
	}
	root, err := Root()
	if err != nil {
		return ""
	}
	return filepath.Join(root, name)
}

// makes a profile the active one, creating its folder if it's new
func Use(name string) error {
	if name == "" {
		return fmt.Errorf("profile name required")
	}
	root, err := Root()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(root, name), 0700); err != nil {
		return fmt.Errorf("create profile dir: %w", err)
	}
	data, err := json.MarshalIndent(appConfig{Active: name}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(appJSONPath(root), data, 0600)
}

// every profile name, one per folder in ~/.edgegrid, sorted
func List() ([]string, error) {
	root, err := Root()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

// removes a profile's folder, and clears the active profile if it was that one
func Delete(name string) error {
	if name == "" {
		return fmt.Errorf("profile name required")
	}
	root, err := Root()
	if err != nil {
		return err
	}
	dir := filepath.Join(root, name)
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("delete profile dir: %w", err)
	}
	if Active() == name {
		data, err := json.MarshalIndent(appConfig{Active: ""}, "", "  ")
		if err == nil {
			_ = os.WriteFile(appJSONPath(root), data, 0600)
		}
	}
	return nil
}

// whether this data folder has joined the tailnet before
// tailscale.ip is only written after a join works; tsnet's own state file exists even after a failed login
func HasJoined(dataDir string) bool {
	return LoadToken(dataDir, "tailscale.ip") != ""
}

// a random hex string, safe for secrets, e.g. 2 bytes gives 4 characters like 3f9a
func RandomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate token: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// reads a saved value from a file in the data folder, or "" if there is none
// e.g. hostname.suffix gives the 4-character suffix like 3f9a
func LoadToken(dataDir, filename string) string {
	data, err := os.ReadFile(filepath.Join(dataDir, filename))
	if err != nil {
		return ""
	}
	return string(data)
}

// writes a value to a file in the data folder that only this user can read
func SaveToken(dataDir, filename, token string) error {
	if err := os.MkdirAll(dataDir, 0700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dataDir, filename), []byte(token), 0600)
}
