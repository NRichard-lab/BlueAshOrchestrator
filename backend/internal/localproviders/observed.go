package localproviders

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

func observationPath(dataDir string, endpoint Endpoint, model Capabilities, field string) string {
	key := sha256.Sum256([]byte(RootURL(endpoint) + "\x00" + model.ID + "\x00" + model.Digest))
	return filepath.Join(dataDir, "local-models", "observed", fmt.Sprintf("%x", key), field+".json")
}

// Observation records facts established by a user turn. Nil fields leave
// earlier observations intact.
type Observation struct {
	Tools    *bool
	Thinking *bool
	Context  int
	Verified bool
}

// RecordObservation writes independent, atomic facts so concurrent runners
// cannot drop observations of other capabilities or models.
func RecordObservation(dataDir string, endpoint Endpoint, model Capabilities, observation Observation) error {
	if dataDir == "" || model.Digest == "" {
		return nil
	}
	if observation.Tools != nil {
		if err := writeObservation(observationPath(dataDir, endpoint, model, "tools"), strconv.FormatBool(*observation.Tools)); err != nil {
			return err
		}
	}
	if observation.Thinking != nil {
		if err := writeObservation(observationPath(dataDir, endpoint, model, "thinking"), strconv.FormatBool(*observation.Thinking)); err != nil {
			return err
		}
	}
	if observation.Context > 0 {
		if err := writeObservation(observationPath(dataDir, endpoint, model, "context"), strconv.Itoa(observation.Context)); err != nil {
			return err
		}
	}
	if observation.Verified {
		return writeObservation(observationPath(dataDir, endpoint, model, "verified"), "true")
	}
	return nil
}

func writeObservation(path, value string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".observation-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	_, err = file.WriteString(value)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

// ResolveCapabilities applies digest-matched observations before overrides.
func ResolveCapabilities(dataDir string, endpoint Endpoint, model Capabilities, override ModelOverride) Capabilities {
	if dataDir != "" && model.Digest != "" {
		if value, ok := readObservation[bool](observationPath(dataDir, endpoint, model, "tools")); ok {
			model.Tools = BoolValue{Value: value, Source: SourceObserved}
		}
		if value, ok := readObservation[bool](observationPath(dataDir, endpoint, model, "thinking")); ok {
			model.Thinking = BoolValue{Value: value, Source: SourceObserved}
		}
		if value, ok := readObservation[int](observationPath(dataDir, endpoint, model, "context")); ok && value > 0 {
			model.Context = IntValue{Value: value, Source: SourceObserved}
		}
		model.Verified, _ = readObservation[bool](observationPath(dataDir, endpoint, model, "verified"))
	}
	return ApplyOverrides(model, override)
}

func readObservation[T bool | int](path string) (T, bool) {
	var value T
	data, err := os.ReadFile(path)
	if err != nil {
		return value, false
	}
	err = json.Unmarshal(data, &value)
	return value, err == nil
}
