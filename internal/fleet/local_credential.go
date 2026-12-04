package fleet

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

func (f *Fleet) localAgentCredential(id string) string {
	return filepath.Join(f.opts.Paths.AgentDir(id), "local-agent-token")
}

func (f *Fleet) revokeLocalAgentCredentialLocked(r *agentRec) {
	delete(f.tokens, r.token)
	r.token = ""
	if err := os.Remove(f.localAgentCredential(r.a.ID)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		f.log.Warn("remove local agent credential", "seat", r.a.ID, "err", err)
	}
}
