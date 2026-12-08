package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"

	"github.com/ArtikGenius/zatvor/internal/atomicfile"
	"github.com/ArtikGenius/zatvor/internal/helper/rules"
)

// MaxStateFile is the largest state.json the helper reads.
const MaxStateFile = 64 << 20

// State is state.json: the boot it belongs to (Clock.BootID) and each
// owner's desired blocks.
type State struct {
	Boot   string                `json:"boot"`
	Owners map[string]OwnerState `json:"owners"`
}

type OwnerState struct {
	SID     string             `json:"sid"`
	Session uint32             `json:"session"`
	Blocks  []rules.GroupBlock `json:"blocks"`
}

func (s State) clone() State {
	c := State{Boot: s.Boot, Owners: make(map[string]OwnerState, len(s.Owners))}
	for k, v := range s.Owners {
		c.Owners[k] = v // Blocks are never mutated in place
	}
	return c
}

// StateStore loads and saves the state.
type StateStore interface {
	// Load returns the saved state; a missing file is an empty State.
	Load() (State, error)
	Save(State) error
}

// FileStore keeps the state in one JSON file, replaced atomically.
type FileStore struct{ Path string }

func (f FileStore) Load() (State, error) {
	fh, err := os.Open(f.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return State{Owners: map[string]OwnerState{}}, nil
	}
	if err != nil {
		return State{}, err
	}
	defer fh.Close()
	b, err := io.ReadAll(io.LimitReader(fh, MaxStateFile+1))
	if err != nil {
		return State{}, err
	}
	if len(b) > MaxStateFile {
		return State{}, fmt.Errorf("state file larger than %d bytes", MaxStateFile)
	}
	var st State
	if err := json.Unmarshal(b, &st); err != nil {
		return State{}, fmt.Errorf("state file: %w", err)
	}
	if st.Owners == nil {
		st.Owners = map[string]OwnerState{}
	}
	return st, nil
}

func (f FileStore) Save(st State) error {
	if st.Owners == nil {
		st.Owners = map[string]OwnerState{}
	}
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return atomicfile.Write(f.Path, b, 0o600)
}
