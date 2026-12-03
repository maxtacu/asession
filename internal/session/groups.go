package session

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Groups are asession's own: no agent has them. They live in one JSON file,
// a map from GroupKey to the group's name.
type Groups struct{ File string }

// DefaultGroups is ~/.config/asession/groups.json (or $XDG_CONFIG_HOME).
func DefaultGroups() Groups {
	return Groups{filepath.Join(configDir("XDG_CONFIG_HOME", ".config"), "asession", "groups.json")}
}

// GroupKey names a session across moves (trash, restore): agent and session id.
func GroupKey(a *Agent, path string) string { return a.Name + ":" + a.SessionID(path) }

// Load reads the groups; a missing file is no groups.
func (g Groups) Load() (map[string]string, error) {
	data, err := os.ReadFile(g.File)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	return m, json.Unmarshal(data, &m)
}

// Set puts the sessions into the named group; an empty name takes them out.
func (g Groups) Set(keys []string, name string) error {
	return g.update(func(m map[string]string) {
		for _, k := range keys {
			if name == "" {
				delete(m, k)
			} else {
				m[k] = name
			}
		}
	})
}

// Rename renames a group, and moves its subgroups with it.
func (g Groups) Rename(from, to string) error {
	return g.update(func(m map[string]string) {
		for k, v := range m {
			if v == from {
				m[k] = to
			} else if strings.HasPrefix(v, from+"/") {
				m[k] = to + v[len(from):]
			}
		}
	})
}

func (g Groups) update(fn func(map[string]string)) error {
	m, err := g.Load()
	if err != nil {
		return err // never overwrite a file we couldn't read
	}
	fn(m)
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(g.File), 0o700); err != nil {
		return err
	}
	return replaceFile(g.File, data, 0o600)
}
