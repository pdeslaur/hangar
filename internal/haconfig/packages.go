package haconfig

import (
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"
)

// packageReloads returns the reloads that going from the packages in the
// directory old to those in new needs, sorted: the domain of each top-level
// key whose configuration changed or, for the entries of an entity domain's
// list that name a platform, like sensor's, that platform. It returns
// ReloadAll when a package it compares doesn't parse.
func packageReloads(old, new string) ([]string, error) {
	before, err := readTree(old)
	if err != nil {
		return nil, err
	}
	after, err := readTree(new)
	if err != nil {
		return nil, err
	}
	reloads := map[string]bool{}
	for name := range joinKeys(before, after) {
		if !isYAML(name) || string(before[name]) == string(after[name]) {
			continue
		}
		was, err := packageTargets(before[name])
		if err != nil {
			return []string{ReloadAll}, nil
		}
		is, err := packageTargets(after[name])
		if err != nil {
			return []string{ReloadAll}, nil
		}
		for target := range joinKeys(was, is) {
			if !slices.EqualFunc(was[target], is[target], sameNode) {
				reloads[target] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(reloads)), nil
}

// packageTargets returns the configuration a package holds, by the reload a
// change to it needs: the domain of each top-level key, or the platform of
// each entry of its list that names one.
func packageTargets(data []byte) (map[string][]*yaml.Node, error) {
	targets := map[string][]*yaml.Node{}
	if len(data) == 0 {
		return targets, nil
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) == 0 {
		return targets, nil
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return targets, nil
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		// Like configuration.yaml, a key can label its domain, as in
		// "automation lights".
		domain, _, _ := strings.Cut(root.Content[i].Value, " ")
		value := root.Content[i+1]
		if value.Kind != yaml.SequenceNode || len(value.Content) == 0 {
			targets[domain] = append(targets[domain], value)
			continue
		}
		for _, entry := range value.Content {
			target := domain
			if platform := mappingValue(entry, "platform"); platform != nil && platform.Kind == yaml.ScalarNode {
				target = platform.Value
			}
			targets[target] = append(targets[target], entry)
		}
	}
	return targets, nil
}

// mappingValue returns the value of key in the mapping n, or nil.
func mappingValue(n *yaml.Node, key string) *yaml.Node {
	if n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

// sameNode reports whether a and b hold the same configuration, whatever
// their comments and style.
func sameNode(a, b *yaml.Node) bool {
	if a.Kind == yaml.AliasNode {
		a = a.Alias
	}
	if b.Kind == yaml.AliasNode {
		b = b.Alias
	}
	if a.Kind != b.Kind || a.Tag != b.Tag || a.Value != b.Value {
		return false
	}
	return slices.EqualFunc(a.Content, b.Content, sameNode)
}

func isYAML(name string) bool {
	ext := filepath.Ext(name)
	return ext == ".yaml" || ext == ".yml"
}

// joinKeys returns the keys of a and b, each once.
func joinKeys[V any](a, b map[string]V) map[string]struct{} {
	keys := map[string]struct{}{}
	for k := range a {
		keys[k] = struct{}{}
	}
	for k := range b {
		keys[k] = struct{}{}
	}
	return keys
}
