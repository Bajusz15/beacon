package state

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type Status struct {
	mu           sync.RWMutex
	LastTag      string    `json:"last_tag"`
	PinnedTag    string    `json:"pinned_tag,omitempty"`
	LastDeployed time.Time `json:"last_deployed"`
	filepath     string
}

// NewStatus creates a new Status instance with persistence
func NewStatus(storageDir string) *Status {
	// Ensure data directory exists
	if err := os.MkdirAll(storageDir, 0755); err != nil {
		fmt.Fprintf(os.Stderr, "[Beacon] Failed to create storage directory %s: %v\n", storageDir, err)
		// Return empty status without persistence if directory creation fails
		return &Status{}
	}

	statusFile := filepath.Join(storageDir, "status.json")

	status := &Status{
		filepath: statusFile,
	}

	// Load existing status if available
	if err := status.Load(); err != nil {
		if !os.IsNotExist(err) {
			fmt.Fprintf(os.Stderr, "[Beacon] Failed to load status: %v\n", err)
		}
	}

	return status
}

func (s *Status) Get() (string, time.Time) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.LastTag, s.LastDeployed
}

func (s *Status) Set(tag string, t time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.LastTag = tag
	s.LastDeployed = t

	// Save to disk
	if err := s.save(); err != nil {
		fmt.Fprintf(os.Stderr, "[Beacon] Failed to save status: %v\n", err)
	}
}

// Load reads the status from the JSON file
func (s *Status) Load() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := os.ReadFile(s.filepath)
	if err != nil {
		return err
	}

	var persisted struct {
		LastTag      string    `json:"last_tag"`
		LastDeployed time.Time `json:"last_deployed"`
		PinnedTag    string    `json:"pinned_tag"`
	}
	if err := json.Unmarshal(data, &persisted); err != nil {
		return err
	}
	s.LastTag = persisted.LastTag
	s.LastDeployed = persisted.LastDeployed
	s.PinnedTag = persisted.PinnedTag
	return nil
}

// save writes the status to the JSON file
func (s *Status) save() error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}

	file, err := os.CreateTemp(filepath.Dir(s.filepath), ".status-*")
	if err != nil {
		return err
	}
	name := file.Name()
	defer func() { _ = os.Remove(name) }()
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(name, s.filepath)
}

// RecordDeployment persists the version and optional pin change together.
func (s *Status) RecordDeployment(tag string, at time.Time, pin *string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	previousTag, previousTime, previousPin := s.LastTag, s.LastDeployed, s.PinnedTag
	s.LastTag, s.LastDeployed = tag, at
	if pin != nil {
		s.PinnedTag = *pin
	}
	if err := s.save(); err != nil {
		s.LastTag, s.LastDeployed, s.PinnedTag = previousTag, previousTime, previousPin
		return err
	}
	return nil
}

func (s *Status) Pinned() string { s.mu.RLock(); defer s.mu.RUnlock(); return s.PinnedTag }
func (s *Status) SetPinned(tag string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.PinnedTag = tag
	return s.save()
}
func NewProjectStatus(base, project string) *Status {
	dir := filepath.Join(base, "state", project)
	_, err := os.Stat(filepath.Join(dir, "status.json"))
	status := NewStatus(dir)
	if os.IsNotExist(err) {
		legacy := NewStatus(filepath.Join(base, project))
		tag, at := legacy.Get()
		if tag != "" {
			status.Set(tag, at)
		}
	}
	return status
}
