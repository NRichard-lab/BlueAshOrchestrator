package filehistory

import (
	"cmp"
	"context"
	"fmt"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/memories/sessionfiles"
)

// DeleteSession is called when a session is deleted. Its files are a memory in
// the user's store, and a memory outlives its session: nothing is removed. Only
// what this process remembered about the folder is dropped, under the capture
// lock, so a capture in flight finishes first.
//
// The user's own "delete these files" is a different action: it moves the memory
// to the store's trash through the row store's ClearSessionArtifacts.
func (c *Capturer) DeleteSession(_ context.Context, id domain.SessionID) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.trackMu.Lock()
	delete(c.freed, id)
	c.trackMu.Unlock()
	delete(c.observed, id)
	delete(c.swept, id)
	return nil
}

// DeleteVersions deletes the version rows of one artifact path, and each of
// their blobs that no other version of the session still refers to, after the
// user deleted that file.
//
// It holds the capture lock, so a capture that read the file before it was
// removed records its version first and that version is deleted here; a later
// capture finds no file.
func (c *Capturer) DeleteVersions(ctx context.Context, sess domain.SessionRecord, relPath string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.observed[sess.ID], relPath)
	sums, err := c.store.DeleteSessionArtifactPathVersions(ctx, sess.ID, relPath)
	if err != nil || len(sums) == 0 {
		return err
	}
	blobs, err := openBlobs(cmp.Or(sess.Metadata.ArtifactDir, sessionfiles.Dir(c.dataDir, sess.ID)))
	if err != nil {
		return fmt.Errorf("delete file versions %s %q: %w", sess.ID, relPath, err)
	}
	defer blobs.close()
	removed := make(map[string]bool, len(sums))
	for _, sum := range sums {
		if !removed[sum] {
			removed[sum] = true
			c.removeUnreferenced(ctx, sess.ID, blobs, sum)
		}
	}
	return nil
}
