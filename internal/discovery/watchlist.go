package discovery

import (
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

// WatchlistEntry holds one company's API slug, display name, and domain.
type WatchlistEntry struct {
	Slug   string `yaml:"slug"`
	Name   string `yaml:"name"`
	Domain string `yaml:"domain"`
}

// Watchlist groups companies by which ATS they use.
type Watchlist struct {
	Greenhouse []WatchlistEntry `yaml:"greenhouse"`
	Lever      []WatchlistEntry `yaml:"lever"`
	Ashby      []WatchlistEntry `yaml:"ashby"`
}

// LoadWatchlist reads and parses a YAML watchlist file from path.
func LoadWatchlist(path string) (*Watchlist, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("watchlist: read %s: %w", path, err)
	}
	var wl Watchlist
	if err := yaml.Unmarshal(data, &wl); err != nil {
		return nil, fmt.Errorf("watchlist: parse %s: %w", path, err)
	}
	return &wl, nil
}
