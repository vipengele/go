package filestore

import (
	"fmt"
	"time"
)

// DefaultInterval is the time between two refresh rounds when Config leaves Interval zero.
const DefaultInterval = time.Minute

// Config is the configuration of a Cache.
type Config struct {
	// Interval is the time between two refresh rounds of Run. Zero means DefaultInterval; a
	// negative Interval is invalid.
	Interval time.Duration `config:"interval" doc:"Time between two refreshes of the files from the store; zero means 1m."`

	// Dir is the directory holding the disk copy of each file. Empty keeps the files in memory
	// only, so Load has no copy to fall back to when the store cannot be read. A directory belongs
	// to one Cache: Load deletes the copies under its prefixes that the store no longer lists.
	Dir string `config:"dir" doc:"Directory holding the disk copy of each file; empty keeps them in memory only."`
}

// Validate reports a negative Interval. A zero Interval is valid and means DefaultInterval.
func (c Config) Validate() error {
	if c.Interval < 0 {
		return fmt.Errorf("filestore: interval %v is not positive", c.Interval)
	}
	return nil
}

// withDefaults returns c with a zero Interval replaced by DefaultInterval.
func (c Config) withDefaults() Config {
	if c.Interval == 0 {
		c.Interval = DefaultInterval
	}
	return c
}
