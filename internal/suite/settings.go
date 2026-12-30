package suite

import (
	"errors"
	"io/fs"
	"strconv"
)

// Settings holds the limits that every engine must use, in place of its own defaults.
type Settings struct {
	PageBytes  int `json:"page_bytes"`  // Size of a page or a block of the main data structure.
	CacheBytes int `json:"cache_bytes"` // Limit of a cache that the engine manages itself.
	LogBytes   int `json:"log_bytes"`   // Amount of new data that starts a move from the log to the main data structure.
}

// ReadSettings reads settings.json.
func ReadSettings(files fs.FS) (Settings, error) {
	var settings Settings
	if err := readJSON(files, "settings.json", &settings); err != nil {
		return Settings{}, err
	}
	if settings.PageBytes <= 0 || settings.CacheBytes <= 0 || settings.LogBytes <= 0 {
		return Settings{}, errors.New("settings.json: each setting must be positive")
	}
	return settings, nil
}

// Args returns the driver options for the settings.
func (s Settings) Args() []string {
	return []string{"--page-bytes", strconv.Itoa(s.PageBytes), "--cache-bytes", strconv.Itoa(s.CacheBytes), "--log-bytes", strconv.Itoa(s.LogBytes)}
}
