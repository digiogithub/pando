package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"

	"github.com/digiogithub/pando/internal/logging"
	"github.com/pelletier/go-toml/v2"
)

// loadedConfig is the configuration as it was last loaded, in JSON. Saves
// compare with this copy and not with the configuration in use, which other
// goroutines may be changing.
var loadedConfig atomic.Pointer[[]byte]

// rememberLoaded keeps the copy of c, which is still loading.
func rememberLoaded(c *Config) {
	data, err := json.Marshal(c)
	if err != nil {
		logging.Warn("Cannot keep a copy of the loaded config", "error", err)
		c.loading.saved = nil
		return
	}
	c.loading.saved = &data
}

// omitUnsetDefaults removes from written, the configuration about to be saved,
// the empty values that nobody chose. Saving encodes the whole Config, so a
// setting missing from the file came out as an explicit false, 0 or "", which
// hides its default from then on.
//
// A value is removed when it is empty, the file did not have it, and it is not
// empty in the loaded configuration after this same update. A setting that the
// user has just turned off is empty there too, and is kept.
func omitUnsetDefaults(cfg *Config, written, original []byte, update func(*Config), format string) ([]byte, error) {
	now, err := updatedLoadedTree(cfg, update, format)
	if err != nil {
		// Saving goes on without the comparison, except for the setting that
		// would leave an endpoint open.
		logging.Warn("Saving the config file with the empty values of settings it did not have", "error", err)
		safe := Config{}
		safe.AGUI.RequireToken = true
		if now, err = updatedTree(&safe, update, format); err != nil {
			return nil, err
		}
	}
	out, err := decodeConfigTree(written, format)
	if err != nil {
		return nil, err
	}
	before, err := decodeConfigTree(original, format)
	if err != nil {
		return nil, err
	}
	if !dropUnset(out, before, now) {
		return written, nil
	}
	return encodeConfigTree(out, format)
}

// updatedLoadedTree returns the loaded configuration after update.
func updatedLoadedTree(cfg *Config, update func(*Config), format string) (map[string]any, error) {
	loaded := loadedConfig.Load()
	if cfg != nil && cfg.loading != nil {
		loaded = cfg.loading.saved
	}
	if loaded == nil {
		return nil, errors.New("there is no copy of the loaded config")
	}
	var c Config
	if err := json.Unmarshal(*loaded, &c); err != nil {
		return nil, fmt.Errorf("failed to read the loaded config: %w", err)
	}
	return updatedTree(&c, update, format)
}

func updatedTree(c *Config, update func(*Config), format string) (map[string]any, error) {
	update(c)
	encoded, err := encodeConfigTree(c, format)
	if err != nil {
		return nil, err
	}
	return decodeConfigTree(encoded, format)
}

func dropUnset(out, before, now map[string]any) (dropped bool) {
	for key, value := range out {
		old, inFile := lookupFold(before, key)
		current, _ := lookupFold(now, key)
		if table, ok := value.(map[string]any); ok {
			oldTable, _ := old.(map[string]any)
			currentTable, _ := current.(map[string]any)
			if dropUnset(table, oldTable, currentTable) {
				dropped = true
				if len(table) == 0 && !inFile {
					delete(out, key)
				}
			}
			continue
		}
		if !inFile && emptyValue(value) && !emptyValue(current) {
			delete(out, key)
			dropped = true
		}
	}
	return dropped
}

// lookupFold finds key whatever its case, as the configuration loader does.
func lookupFold(m map[string]any, key string) (any, bool) {
	if v, ok := m[key]; ok {
		return v, true
	}
	for k, v := range m {
		if strings.EqualFold(k, key) {
			return v, true
		}
	}
	return nil, false
}

func emptyValue(v any) bool {
	if v == nil {
		return true
	}
	if n, ok := v.(json.Number); ok {
		f, err := n.Float64()
		return err == nil && f == 0
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Slice, reflect.Map:
		return rv.Len() == 0
	}
	return rv.IsZero()
}

func decodeConfigTree(data []byte, format string) (map[string]any, error) {
	var m map[string]any
	if format == "toml" {
		if err := toml.Unmarshal(data, &m); err != nil {
			return nil, fmt.Errorf("failed to re-parse TOML: %w", err)
		}
		return m, nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber() // keeps large integers exact
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("failed to re-parse JSON: %w", err)
	}
	return m, nil
}

func encodeConfigTree(v any, format string) ([]byte, error) {
	if format == "toml" {
		return toml.Marshal(v)
	}
	return json.MarshalIndent(v, "", "  ")
}
