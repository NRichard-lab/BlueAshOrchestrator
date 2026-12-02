package localagent

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/aoagents/agent-orchestrator/backend/internal/localagent/generate"
)

// transcriptVersion is the only transcript shape this build writes.
const transcriptVersion = 1

// sessionIDPrefix marks ids this runner issued.
const sessionIDPrefix = "lm-"

// TranscriptMessage is one conversation entry kept on disk.
type TranscriptMessage struct {
	// ID is stable across replays, so a reloaded history groups the same way
	// it did live.
	ID         string              `json:"id"`
	Role       string              `json:"role"`
	Content    string              `json:"content"`
	Thinking   string              `json:"thinking,omitempty"`
	Calls      []generate.ToolCall `json:"toolCalls,omitempty"`
	ToolID     string              `json:"toolId,omitempty"`
	ToolName   string              `json:"toolName,omitempty"`
	ToolTitle  string              `json:"toolTitle,omitempty"`
	ToolKind   acp.ToolKind        `json:"toolKind,omitempty"`
	Compact    bool                `json:"compact,omitempty"`
	ToolStatus acp.ToolCallStatus  `json:"toolStatus,omitempty"`
}

// transcript is one session's conversation.
type transcript struct {
	Version   int                 `json:"version"`
	ID        string              `json:"id"`
	Cwd       string              `json:"cwd"`
	Model     string              `json:"model,omitempty"`
	Title     string              `json:"title,omitempty"`
	CreatedAt time.Time           `json:"createdAt"`
	UpdatedAt time.Time           `json:"updatedAt"`
	Messages  []TranscriptMessage `json:"messages"`
}

// store keeps transcripts under <data dir>/local-models/sessions.
type store struct {
	dir string
}

func newStore(dataDir string) store {
	return store{dir: filepath.Join(dataDir, "local-models", "sessions")}
}

// newSessionID returns a fresh id.
func newSessionID() (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return sessionIDPrefix + hex.EncodeToString(raw[:]), nil
}

func newMessageID() string {
	var raw [8]byte
	_, _ = rand.Read(raw[:])
	return hex.EncodeToString(raw[:])
}

// validSessionID accepts only ids this runner issues. The id becomes a file
// name, so anything else, a path separator above all, is refused.
func validSessionID(id string) bool {
	rest, ok := strings.CutPrefix(id, sessionIDPrefix)
	if !ok || len(rest) != 24 {
		return false
	}
	_, err := hex.DecodeString(rest)
	return err == nil
}

var errInvalidSessionID = errors.New("not a Local Models session id")

func (s store) path(id string) (string, error) {
	if !validSessionID(id) {
		return "", errInvalidSessionID
	}
	return filepath.Join(s.dir, id+".json"), nil
}

// load reads a transcript. found is false when the session has no completed
// turn yet, which is not an error: nothing is written before one.
func (s store) load(id string) (t transcript, found bool, err error) {
	path, err := s.path(id)
	if err != nil {
		return transcript{}, false, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return transcript{}, false, nil
		}
		return transcript{}, false, fmt.Errorf("read transcript: %w", err)
	}
	t, err = decodeTranscript(data)
	if err != nil {
		return transcript{}, false, fmt.Errorf("transcript %s: %w", id, err)
	}
	t.ID = id
	return t, true, nil
}

// OpenTranscript opens a runner-owned transcript for read-only indexing.
func OpenTranscript(dataDir, id string) (*os.File, error) {
	if dataDir == "" || !validSessionID(id) {
		return nil, os.ErrNotExist
	}
	root, err := os.OpenRoot(dataDir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return root.Open(filepath.Join("local-models", "sessions", id+".json"))
}

// ReadTranscript decodes the entries in an open runner-owned transcript.
func ReadTranscript(input io.Reader) ([]TranscriptMessage, error) {
	const maxIndexTranscript = 64 << 20
	data, err := io.ReadAll(io.LimitReader(input, maxIndexTranscript+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxIndexTranscript {
		return nil, errors.New("transcript exceeds the search indexing size limit")
	}
	snapshot, err := decodeTranscript(data)
	return snapshot.Messages, err
}

func decodeTranscript(data []byte) (transcript, error) {
	var snapshot transcript
	// Unmarshal requires the input to contain exactly one JSON value.
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return transcript{}, fmt.Errorf("invalid JSON: %w", err)
	}
	if snapshot.Version > transcriptVersion {
		return transcript{}, errors.New("written by a newer version")
	}
	return snapshot, nil
}

// save writes a transcript atomically. Transcripts hold the user's own
// conversation, so the file is private to them.
func (s store) save(t transcript) error {
	path, err := s.path(t.ID)
	if err != nil {
		return err
	}
	t.Version = transcriptVersion
	data, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("write transcript: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("write transcript: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("write transcript: %w", err)
	}
	return nil
}
