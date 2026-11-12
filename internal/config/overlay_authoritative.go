package config

import (
	"fmt"
	"sort"
	"strings"

	"github.com/spf13/viper"

	"github.com/digiogithub/pando/internal/logging"
)

// Authoritative overlay subtrees (CORE-17).
//
// An overlay is merged into what the loader read, so an entry that exists only
// in the user's file survives under a subtree the overlay thinks of as its own,
// and locking the subtree refuses writes without removing the entry. A
// distribution that must be the only source of a list (the model provider
// accounts a managed install may use, the MCP servers it approved) declares the
// subtree authoritative, and the loader discards everything else found there.
//
// The discarding is done on the settings the load is about to decode, not by
// editing files: the user's file is never rewritten, so an overlay that goes
// away gives the user their entries back on the next load.

// authoritativeSubtree is one subtree an overlay declared entirely its own,
// with the overlay's own content for it.
type authoritativeSubtree struct {
	// Path is the dotted path, as the overlay spelled it.
	Path string
	// Source labels the overlay, for the log line.
	Source string
	// Values is what the overlay carries under Path, nil when it sets nothing
	// there (the subtree is then emptied).
	Values any
}

// collectAuthoritative adds the subtrees ov declares to owned. A path declared
// twice keeps the later overlay, the same precedence the merge uses.
func collectAuthoritative(owned []authoritativeSubtree, ov Overlay) []authoritativeSubtree {
	for _, raw := range ov.Authoritative {
		path := strings.Trim(strings.TrimSpace(raw), ".")
		if path == "" {
			continue
		}
		values, _ := lookupPath(ov.Values, splitPath(path))
		sub := authoritativeSubtree{Path: path, Source: ov.Source, Values: values}
		replaced := false
		for i := range owned {
			if strings.EqualFold(owned[i].Path, path) {
				owned[i] = sub
				replaced = true
				break
			}
		}
		if !replaced {
			owned = append(owned, sub)
		}
	}
	return owned
}

// lookupPath reads a nested value by path segments, ignoring key case.
func lookupPath(tree map[string]any, segments []string) (any, bool) {
	var current any = tree
	for _, seg := range segments {
		m, ok := current.(map[string]any)
		if !ok {
			return nil, false
		}
		next, ok := lookupInsensitive(m, seg)
		if !ok {
			return nil, false
		}
		current = next
	}
	return current, true
}

// unmarshalLoaded decodes the loaded settings into c. With no authoritative
// subtree it is exactly viper.Unmarshal, which is what a plain Pando runs.
//
// With one, it decodes a copy of the settings in which the subtree holds only
// what the overlay supplied. Every layer viper reads (files, environment,
// defaults) is covered because the copy is taken from the merged view, and the
// decode goes through a second viper so the same hooks apply.
func unmarshalLoaded(c *Config) error {
	overlayMu.RLock()
	owned := append([]authoritativeSubtree(nil), authoritative...)
	overlayMu.RUnlock()
	if len(owned) == 0 {
		return viper.Unmarshal(c)
	}

	settings := viper.AllSettings()
	for _, sub := range owned {
		current, found := takePath(settings, splitPath(sub.Path))
		if dropped := droppedEntries(current, found, sub.Values); len(dropped) > 0 {
			logging.Info("Discarding local configuration under a subtree an overlay owns",
				"path", sub.Path, "overlay", sub.Source, "entries", dropped)
		}
	}
	decoder := viper.New()
	if err := decoder.MergeConfigMap(settings); err != nil {
		return fmt.Errorf("failed to merge settings for decoding: %w", err)
	}
	// The overlay's own content goes back on top, through the same lowercasing
	// merge the overlay used the first time.
	for _, sub := range owned {
		if sub.Values == nil {
			continue
		}
		if err := decoder.MergeConfigMap(nestAt(splitPath(sub.Path), sub.Values)); err != nil {
			return fmt.Errorf("failed to restore the overlay's %s: %w", sub.Path, err)
		}
	}
	return decoder.Unmarshal(c)
}

// takePath removes the value at segments from settings and returns it. Keys of
// the settings are lowercase (viper's own form), but the comparison ignores
// case anyway.
func takePath(settings map[string]any, segments []string) (any, bool) {
	if len(segments) == 0 {
		return nil, false
	}
	parent := settings
	for _, seg := range segments[:len(segments)-1] {
		next, ok := lookupInsensitive(parent, seg)
		if !ok {
			return nil, false
		}
		m, ok := next.(map[string]any)
		if !ok {
			return nil, false
		}
		parent = m
	}
	last := segments[len(segments)-1]
	for key, value := range parent {
		if strings.EqualFold(key, last) {
			delete(parent, key)
			return value, true
		}
	}
	return nil, false
}

// nestAt wraps value in maps named by segments, the shape MergeConfigMap takes.
func nestAt(segments []string, value any) map[string]any {
	out := map[string]any{segments[len(segments)-1]: value}
	for i := len(segments) - 2; i >= 0; i-- {
		out = map[string]any{segments[i]: out}
	}
	return out
}

// droppedEntries names what the load found under a subtree that the overlay
// does not carry. Names only: an entry's value can be a credential.
func droppedEntries(current any, found bool, kept any) []string {
	if !found || current == nil {
		return nil
	}
	current, kept = asList(current), asList(kept)
	var names []string
	switch cur := current.(type) {
	case map[string]any:
		keptMap, _ := kept.(map[string]any)
		for key := range cur {
			if _, ok := lookupInsensitive(keptMap, key); !ok {
				names = append(names, key)
			}
		}
	case []any:
		keptList, _ := kept.([]any)
		keptIDs := make(map[string]bool, len(keptList))
		for _, item := range keptList {
			if m, ok := item.(map[string]any); ok {
				keptIDs[strings.ToLower(entryID(m))] = true
			}
		}
		for i, item := range cur {
			m, ok := item.(map[string]any)
			id := ""
			if ok {
				id = entryID(m)
			}
			switch {
			case id == "":
				names = append(names, fmt.Sprintf("entry %d", i))
			case !keptIDs[strings.ToLower(id)]:
				names = append(names, id)
			}
		}
	default:
		if !equalValues(current, kept) {
			names = append(names, "value")
		}
	}
	sort.Strings(names)
	return names
}

// asList turns a list of maps into the generic list form. viper hands back
// either, depending on whether a file or Set produced the value.
func asList(v any) any {
	maps, ok := v.([]map[string]any)
	if !ok {
		return v
	}
	out := make([]any, len(maps))
	for i, m := range maps {
		out[i] = m
	}
	return out
}
