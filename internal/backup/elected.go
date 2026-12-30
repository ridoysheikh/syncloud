package backup

import (
	"os"
	"path/filepath"
	"strings"
)

// elected marks a claim the controllers' vote made (Phase 30d): the vote
// already proves who leads, so nothing waits for the storage.
const elected = "elected"

// WriteElected asks a controller that was just elected to take the storage
// over in the background.
func WriteElected(dataDir string) error {
	return os.WriteFile(filepath.Join(dataDir, claimFile), []byte(elected+"\n"), 0o600)
}

// claimBlocks reports a claim that nothing may be written ahead of: one a
// person or a recovery made.
func (m *Manager) claimBlocks() bool {
	b, err := os.ReadFile(filepath.Join(m.dataDir, claimFile))
	return err == nil && strings.TrimSpace(string(b)) != elected
}
