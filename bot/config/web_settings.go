package config

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// IsEnvOverridden reports whether key is currently overridden by a MUSICBOT_*
// environment variable. Writing such a key to the config file would have no
// effect after the next restart, so the Web settings API refuses to.
func IsEnvOverridden(key string) bool {
	for _, k := range envOverridableKeys {
		if strings.EqualFold(k, key) {
			v, ok := os.LookupEnv(EnvName(k))
			if _, skip := envSkipEmptyKeys[k]; skip && strings.TrimSpace(v) == "" {
				return false // ignored by applyEnvOverrides
			}
			return ok
		}
	}
	return false
}

// SetGlobalKeys writes top-level (section-less) key-values to the INI config
// file, preserving comments and formatting, and applies them to the in-memory
// config. Callers are responsible for validating values.
//
// The in-memory update is a viper Set; viper is not safe for a write racing
// concurrent reads, so this is meant for rare, admin-driven changes.
func (c *Config) SetGlobalKeys(pairs map[string]string) error {
	if c == nil || c.v == nil {
		return fmt.Errorf("config is nil")
	}
	if len(pairs) == 0 {
		return nil
	}
	path := strings.TrimSpace(c.path)
	if path == "" {
		return fmt.Errorf("config has no file path")
	}
	if !strings.EqualFold(filepath.Ext(path), ".ini") {
		return fmt.Errorf("persisting settings requires an .ini config file")
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if err := ensureParentDir(path); err != nil {
		return err
	}
	if err := upsertGlobalINIKeys(path, pairs); err != nil {
		return err
	}
	for k, v := range pairs {
		c.v.Set(k, v)
	}
	return nil
}

// upsertGlobalINIKeys replaces or appends keys in the section-less region at
// the top of an INI file (everything before the first [section] header).
func upsertGlobalINIKeys(path string, pairs map[string]string) error {
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	content := string(data)
	lineSep := "\n"
	if strings.Contains(content, "\r\n") {
		lineSep = "\r\n"
	}
	var lines []string
	if content != "" {
		lines = strings.Split(content, lineSep)
	}

	end := len(lines)
	for i, line := range lines {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]") {
			end = i
			break
		}
	}

	pending := make(map[string]string, len(pairs))
	for k, v := range pairs {
		if k = strings.TrimSpace(k); k != "" {
			pending[strings.ToLower(k)] = k + "\x00" + formatINIPersistValue(v)
		}
	}

	for i := 0; i < end; i++ {
		line := lines[i]
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") || strings.HasPrefix(t, ";") {
			continue
		}
		eq := strings.Index(line, "=")
		if eq < 0 {
			continue
		}
		last := valueEndLine(lines, i, end)
		entry, ok := pending[strings.ToLower(strings.TrimSpace(line[:eq]))]
		if !ok {
			i = last
			continue
		}
		value := entry[strings.IndexByte(entry, 0)+1:]
		rest := line[eq+1:]
		j := 0
		for j < len(rest) && (rest[j] == ' ' || rest[j] == '\t') {
			j++
		}
		replacement := line[:eq+1] + rest[:j] + value
		lines = append(lines[:i], append([]string{replacement}, lines[last+1:]...)...)
		end -= last - i
		delete(pending, strings.ToLower(strings.TrimSpace(line[:eq])))
	}

	if len(pending) > 0 {
		keys := make([]string, 0, len(pending))
		for k := range pending {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		extra := make([]string, 0, len(keys)+1)
		for _, k := range keys {
			entry := pending[k]
			sep := strings.IndexByte(entry, 0)
			extra = append(extra, fmt.Sprintf("%s = %s", entry[:sep], entry[sep+1:]))
		}
		// Insert after the last global key/value content, skipping trailing
		// blank lines and a comment block that introduces the first section
		// (e.g. "# netease plugin" right above [plugins.netease]).
		isBlank := func(i int) bool { return strings.TrimSpace(lines[i]) == "" }
		isComment := func(i int) bool {
			t := strings.TrimSpace(lines[i])
			return strings.HasPrefix(t, "#") || strings.HasPrefix(t, ";")
		}
		at := end
		for at > 0 && isBlank(at-1) {
			at--
		}
		if end < len(lines) {
			c := at
			for c > 0 && isComment(c-1) {
				c--
			}
			if c < at && c > 0 && isBlank(c-1) {
				at = c
				for at > 0 && isBlank(at-1) {
					at--
				}
			}
		}
		if at < len(lines) && !isBlank(at) {
			extra = append(extra, "")
		}
		newLines := make([]string, 0, len(lines)+len(extra))
		newLines = append(newLines, lines[:at]...)
		newLines = append(newLines, extra...)
		newLines = append(newLines, lines[at:]...)
		lines = newLines
	}

	out := strings.Join(lines, lineSep)
	if !strings.HasSuffix(out, lineSep) {
		out += lineSep
	}
	return atomicWriteFile(path, []byte(out), 0o644)
}
